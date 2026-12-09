# Goom Cafe server: how it is built

This is the map of the Go core. It says where things are, where the things that do not
exist yet will go, and the few rules that keep three people able to work in it at once.

It follows the technical design (`GOOM-CAFE-TECHNICAL-DESIGN`). Where the two disagree,
the design wins; correct this file.

What is built, in which order, and what must be true before moving on is in
[`docs/BACKEND-PLAN.md`](../docs/BACKEND-PLAN.md): the backend in six phases.

## 1. The layout

```
server/
├── cmd/goomcafe/          the program: serve, version, healthcheck
├── internal/
│   ├── app/               puts everything together; the only package that knows all the others
│   │   ├── app.go         start, serve, stop gracefully
│   │   └── routes.go      the route table; one line per feature
│   ├── config/            settings from GOOMCAFE_* variables, checked once at start
│   ├── platform/          shared tools; no business rules; no third-party packages
│   │   ├── apierr/        the one error format, and the general error codes
│   │   ├── httpx/         router, middleware, JSON in and out, the one place errors are written
│   │   ├── logx/          the logger, and the "no names in logs" rule in code
│   │   └── buildinfo/     version and commit, stamped in at build time
│   └── system/            /healthz, /readyz, /api/v1/meta; also the model of a feature package
├── .env.example           every setting, with its default
├── Dockerfile
└── go.mod                 module goomcafe.et/server
```

Everything is under `internal/`, so nothing outside this program can import it.

### Where the next pieces go

| Piece | Package | Comes with |
|---|---|---|
| Database pool, transactions | `internal/platform/db` | GOO-14 |
| Migrations (goose, SQL files, built into the program) | `server/migrations/`, plus a `goomcafe migrate` command | GOO-14 |
| Who is calling: staff ID, role, branch | `internal/platform/actor` (the type and its place in the context) | GOO-44 |
| Logins, tokens, the login middleware | `internal/auth` | GOO-44 |
| Branches, staff, roles | `internal/staff` | GOO-86 |
| The audit log | `internal/audit` | GOO-87 |
| Tables, menus, shifts, orders, requests, payments, stock, ratings, reports | one package each under `internal/` | their own tasks |
| Events and the open lines (`/events`) | `internal/events` | Sprint 6 |
| Background jobs runner | `internal/platform/jobs` | with the first job |
| Money in cents, the VAT part | `internal/platform/money` | payments |
| The Goom Verify client, and its fake for tests | `internal/goomverify` | Sprint 10 |
| The buzz relay client | `internal/buzz` | Sprint 7 |
| The built guest pages, staff pages and the APK | `internal/web` | when the core first serves them |

## 2. The rules

These are the decisions that are expensive to change later. Each has its reason.

### 2.1 Features do not import each other

- A **feature** is one package under `internal/` that owns one part of the product: its
  routes, its rules and its queries.
- A feature may import `platform/*`. It never imports another feature, and never `app`.
- When a feature needs something from another (orders need to write a stock movement), it
  declares a small interface for what it needs, and `app` passes the other feature in.
- `platform/*` never imports a feature.

**Why:** three people add server code in the same sprints. With this rule their work meets
in one place only, `app/routes.go`, one line each.

### 2.2 One way out for errors

- A handler **returns** its error. It never writes one.
- To tell the client something, return an `apierr` error:
  `return apierr.NotFound("No such table.")`.
- Anything else a handler returns becomes `internal_error`. Its text is logged with the
  request ID and never sent.
- A feature's own codes (`receipt_already_used`) are written in the contract first, then
  used with `apierr.New` or `apierr.Conflict`.
- A code is never renamed or reused. Screens choose their Amharic or English text from it.

**Why:** the format is promised to the app and the pages in `contract/openapi.yaml`. One
writer (`httpx.WriteError`) means it cannot drift, feature by feature.

### 2.3 Logs carry IDs, never names or receipt references

Payer names are deleted after 30 days. A log that holds them would undo that.

What the code enforces:

- **Sensitive keys are redacted.** `payer_name`, `reference`, `query_ref`, `phone`, `pin`,
  `password`, `*_key`, `*_token`, `sticker_code` and their relatives print as
  `[redacted]`. The list is in `logx/redact.go`.
- **Structs and maps are not printed.** `slog.Any("payment", p)` prints
  `[not logged: payments.Payment]`. To log a type, give it a `LogValue` method that picks
  its safe fields.
- **The access log holds the route, never the path.** It prints `GET /t/{code}`, not the
  sticker code; no query string, no header, no body.
- **The client's own request ID is ignored.** The server always makes a fresh one.
- **Secrets use `logx.Secret`.** It prints as `[redacted]` everywhere, JSON included.

What the code cannot enforce, so reviews must:

- **Never build a log message or an error string out of a name or a reference.**
  `fmt.Errorf("payer %s not found", name)` leaks. Use IDs.
- **Never log a PostgreSQL error's `Detail` field.** It repeats the row's values.

Use `logx.From(ctx)` inside a request. It already carries the request ID.

### 2.4 No global timeout; a timeout per group of routes

- The HTTP server has **no** read or write timeout. Either would cut the open lines
  (`/events`), which stay open for hours.
- Normal routes get their limit from `httpx.Timeout` on their group. The `/api/v1` group
  has it already.
- Streaming routes are registered on the root router, outside that group.
- Handlers pass `r.Context()` to everything slow (the database, Goom Verify). When the
  time is up, the context ends and the client gets `timeout`.

### 2.5 Settings are read once, in one place

- Only `config` reads the environment. Everything else receives values.
- A new setting is a field in `Config`, a line in `Load`, a name in `Keys` and a line in
  `.env.example`. A test fails if `.env.example` is missed.
- A secret setting has the type `logx.Secret` and stays out of `Config.LogValue`.

### 2.6 Request bodies are strict

`httpx.DecodeJSON` refuses a body that is not `application/json`, is too large, has an
unknown field or has anything after the JSON value.

- **Unknown fields:** the app and the pages are generated from the contract and ship with
  the server, so an unknown field is a bug, found at once.
- **The content type:** a browser must ask permission before it sends JSON to another
  site, and this server never grants it (it sends no CORS headers). That stops another
  website from sending orders or calls with a guest's cookie.

### 2.7 The API is versioned in the path

Every route is under `/api/v1`. The waiter app, the pages and the server ship together in
one package, so `v1` can grow freely: new endpoints, new fields, new error codes. A `v2`
is only for the day an old app must keep working against a new server.

## 3. The address space of one installation

| Address | What | Where |
|---|---|---|
| `/healthz`, `/readyz` | Is the program alive; can it serve | `system` |
| `/api/v1/…` | The API in `contract/openapi.yaml` | every feature |
| `/events` | The open lines (Server-Sent Events) | reserved for `events` |
| `/t/<sticker code>` | The guest pages | reserved for `web` |
| `/staff/…` | The staff pages | reserved for `web` |
| `/app/…` | The waiter app's APK | reserved for `web` |

`/healthz` answers as long as the program runs. `/readyz` runs the checks that parts add
with `health.Add` (the database adds `"db"`), and answers 503 while one fails.

## 4. The life of a request

```
Caddy (HTTPS)
  └─ httpx.Observe          request ID, request logger, one access log line at the end
      └─ httpx.Recover      a panic becomes a 500 in the error format, logged with its stack
          └─ httpx.SecurityHeaders
              └─ httpx.Router              no route: 404 or 405, in the error format
                  └─ the group's middleware (NoStore, Timeout; later: login, role)
                      └─ the handler       returns an error, or writes its answer
```

## 5. Adding a feature

`internal/system` is the smallest example. For a feature called `tables`:

1. **Write the endpoints in `contract/openapi.yaml`** and get them reviewed.
2. **Create `internal/tables/`** with a `Register` function:

   ```go
   package tables

   func Register(api *httpx.Router, store Store) {
       h := &handlers{store: store}
       api.Get("/branches/{branch_id}/tables", h.list)
       api.Post("/branches/{branch_id}/tables", h.create)
   }

   func (h *handlers) create(w http.ResponseWriter, r *http.Request) error {
       var req createRequest
       if err := httpx.DecodeJSON(w, r, &req); err != nil {
           return err
       }
       if req.Number < 1 {
           return apierr.Validation(apierr.Field{Field: "number", Code: "too_small", Message: "Table numbers start at 1."})
       }
       table, err := h.store.Create(r.Context(), r.PathValue("branch_id"), req.Number)
       if err != nil {
           return err // becomes internal_error, logged with the request ID
       }
       return httpx.JSON(w, http.StatusCreated, table)
   }
   ```

3. **Add one line to `app/routes.go`:** `tables.Register(api, tableStore)`.
4. **Test the handlers** with `httptest`, as `system_test.go` does.

## 6. Data conventions

From the design documents; they apply to every table and every JSON field.

- **Money** is an integer number of cents. Never a float. JSON names end in `_cents`.
- **VAT** is inside every price.
- **Times** are stored and sent in UTC (RFC 3339). Screens show Addis time.
- **IDs** are UUIDs.
- **Almost every table carries `branch_id`**, and every query filters by it.
- **Money rows and the audit log are never deleted.** A cancellation is a new row.
- **JSON names** are `snake_case`.

## 7. Planned, and why it is not here yet

Nothing below needs a change to what exists. Each has its place already.

- **The database (GOO-14).** One suggestion, to settle in that task: keep each feature's
  SQL and its generated sqlc code inside the feature, and share one transaction helper in
  `platform/db`. sqlc's code accepts a transaction, so "confirm an order" can mark the
  order, write the stock movements and write the events in **one transaction** while each
  feature still owns its own queries.
- **Events.** Every change writes its event in the same transaction as the change. The
  function that appends an event therefore takes the transaction as an argument.
- **Stopping with open lines.** When `/events` exists, its hub must close its lines when
  the server stops (`http.Server.RegisterOnShutdown`), or stopping waits for the full
  shutdown timeout. `app.go` marks the spot.
- **Background jobs** run inside this program. `app.Serve` will start the runner next to
  the HTTP server and stop it the same way.
- **The client's address** (for rate limits) must come from Caddy's forwarded header, and
  only when the request really came from Caddy. It is not logged today.
- **Addis time.** The night report needs the `Africa/Addis_Ababa` time zone. The Docker
  image carries time zones; importing `time/tzdata` makes the program carry its own.

## 8. Decisions for Abreham to confirm

He owns the server. These were made to get the skeleton working, and each is cheap to
change now and expensive later.

| Decision | Chosen | The other way |
|---|---|---|
| Module path | `goomcafe.et/server` (a name; nothing is fetched from it) | The repository's own path, once it exists. One find-and-replace. |
| Router | The standard library's, with a thin wrapper | chi. The technical design allows either. |
| One Go module per program | `server/` now; `relay/` gets its own | One module at the repository root. Separate modules keep the relay's Google packages out of the program clients receive. |
| Sharing with the relay | `platform/*` has no dependencies, so it can move to a shared module | Copy what the relay needs |
| Validation status | 422 `validation_failed`, with `fields` | 400 |
| Unknown JSON fields | Refused | Ignored |
| Contract format | OpenAPI 3.0.3, the widest support in Dart and TypeScript generators | 3.1 |
