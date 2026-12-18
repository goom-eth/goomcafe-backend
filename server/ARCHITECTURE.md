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
├── cmd/goomcafe/          the program: serve, migrate, setup, keys, stickers, version, healthcheck
├── internal/
│   ├── app/               puts everything together; the only package that knows all the others
│   │   ├── app.go         start, serve, stop gracefully; Deps: what main opens and passes in
│   │   └── routes.go      the route table; one line per feature
│   ├── config/            settings from GOOMCAFE_* variables, checked once at start
│   ├── platform/          shared tools; no business rules
│   │   ├── apierr/        the one error format, and the general error codes
│   │   ├── httpx/         router, middleware, JSON in and out, the one place errors are written
│   │   ├── logx/          the logger, and the "no names in logs" rule in code
│   │   ├── buildinfo/     version and commit, stamped in at build time
│   │   ├── db/            the PostgreSQL pool, transactions (and read-only snapshots), reading its errors
│   │   ├── migrate/       applies the migrations; says whether the database fits the program
│   │   ├── dbtest/        gives each test a database of its own
│   │   ├── actor/         the caller of a request: staff ID, role, branch. IDs only
│   │   ├── access/        the five levels; the router that requires one for every route
│   │   ├── valid/         field checks that gather every problem into one answer
│   │   ├── clock/         the clock, which tests can set
│   │   ├── passhash/      passwords and PINs as bcrypt hashes; the server's own random secrets as SHA-256
│   │   ├── ratelimit/     limits per address, slowing down wrong tries; the client's address behind Caddy
│   │   ├── photos/        the menu's photos on disk: checked by their content, stored, served at /photos/
│   │   ├── jobs/          the background jobs: each runs every so often, from start to stop
│   │   ├── phone/         Ethiopian mobile numbers, in one form
│   │   └── ethiopian/     a Gregorian date in the Ethiopian calendar
│   ├── system/            /healthz, /readyz, /api/v1/meta; also the model of a feature package
│   ├── auth/              the two logins, the token or a page's cookie, the check on every request; a waiter's phone
│   ├── devices/           the waiters' phones: one-time join codes, joining, removing
│   ├── setup/             creates the cafe and the first owner ("goomcafe setup")
│   ├── audit/             the audit log: one entry per change, in its transaction; reading it in pages, filtered by branch, person, day and action
│   ├── events/            the events of service, in order; the hub and the open lines (GET /api/v1/events)
│   ├── staff/             the managers and waiters of each branch; who may manage whom
│   ├── tables/            the areas and tables of each branch, and the codes on their stickers
│   ├── stickers/          a branch's sticker sheet as a PDF: QR codes, the cafe's name, the tables in English and Amharic (fonts embedded)
│   ├── menus/             shared menus, each branch's copy, categories, items, sizes, options, photos; giving a menu
│   ├── shifts/            each branch's shifts, opened and closed by a manager; which waiter has which tables
│   ├── guest/             what a guest's phone reads with no login: the table a sticker opens, and its menu
│   ├── service/           live service: guests' phones and their guard, visits, orders, requests, helping
│   ├── buzz/              what buzzes a waiter's phone: settings, push tokens, the buzzes read from the events, the relay client
│   ├── ratings/           the guests' stars for a visit and thumbs for their dishes, once settled; each waiter's stars, each dish's thumbs
│   ├── stock/             each branch's ingredients, the recipes of its menu, the stock's movements (orders, deliveries, counts, waste) and its warnings
│   ├── reports/           the report queries: the money by way and bank, what each person did, discounts, printed receipts that differ, tables closed unpaid or open; each branch's days, the night report made at the closing time and kept, the day so far; the shift cash check and the cash handed in; the owner's Today of every branch, staff numbers, receipts that differ and the prices changed
│   ├── yeardata/          a year of a cafe's service, made for tests: the report queries are timed on it
│   └── cafe/              the cafe and its branches, and each one's closing time; also the model of a feature's queries
│       ├── queries.sql    the SQL, written by hand
│       └── cafedb/        the Go for it, written by sqlc; never edited
├── migrations/            the schema: numbered SQL files, built into the program
├── tools/go.mod           pins the tools that generate code (sqlc); not part of the program
├── sqlc.yaml              which queries become which package
├── compose.yaml           the development database
├── .env.example           every setting, with its default
├── Dockerfile
└── go.mod                 module goomcafe.et/server
```

Everything is under `internal/`, so nothing outside this program can import it.

Third-party packages are few, and each stays in one place: **pgx** (the PostgreSQL driver)
in `platform/db` and in generated query code, **goose** (migrations) in `platform/migrate`,
**golang-jwt** (tokens) in `auth`, **x/crypto/bcrypt** in `platform/passhash`, and
**google/uuid** for IDs.

### Where the next pieces go

| Piece | Package | Comes with |
|---|---|---|
| Payments, stock, ratings, reports | one package each under `internal/` | their own tasks |
| Money in cents, the VAT part | `internal/platform/money` | payments |
| The Goom Verify client, and its fake for tests | `internal/goomverify` | Sprint 10 |
| The built guest pages, staff pages and the APK | `internal/web` | when the core first serves them |

## 2. The rules

These are the decisions that are expensive to change later. Each has its reason.

### 2.1 Features do not import each other

- A **feature** is one package under `internal/` that owns one part of the product: its
  routes, its rules and its queries.
- A feature may import `platform/*`. It never imports another feature, and never `app`.
- When a feature needs something from another (orders need to write a stock movement), it
  declares a small interface for what it needs, and `app` passes the other feature in.
  Today: `tables` and `staff` ask `shifts` to take a table or a person off
  (`tables.Shifts`, `staff.Shifts`), and `shifts` tells `service` when who serves which
  table changed, so that open requests follow (`shifts.Service`); `payments` asks `service`
  who is told about a visit, and to settle a visit that owes nothing (`payments.Service`);
  `service` asks `stock` to take what confirmed lines use off the stock, and to put back
  what a cancelled part took (`service.Stock`), just before it records its events, since
  `stock` records its own (`stock.low`). Each call is the last step of the caller's transaction.
- A feature may also follow another through the events, after the fact: `buzz` reads the
  events in order, from a cursor of its own, and decides the buzzes from them. Nothing
  waits for a buzz.
- `platform/*` never imports a feature.
- **Two records are the exception: `audit` and `events`.** Every change writes to
  them, inside its own transaction, so every feature imports them directly and receives
  the `*audit.Log` from `app`. They import no feature in return, and they hold no rule of
  any feature: only how an entry is written and read.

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
- Streaming routes are registered outside that group: on a second group with the same
  prefix and no time limit (`access.Router.On`), so that they are still checked against
  the contract.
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
- **A PATCH changes only what it sends.** Its fields are `httpx.Optional[T]` (may be left
  out, never null) or `httpx.Nullable[T]` (null clears it), and `httpx.DecodePatch` reads
  it: an empty PATCH, or null where it is not allowed, is `validation_failed`.
- **Field checks gather every problem** into one `validation_failed`, so a screen marks
  every wrong field at once: `var v valid.Fields; name := v.Name("name", req.Name); …;
  return v.Err()`. Package `valid` holds the contract's limits (a name is 1 to 80
  characters, counted as characters, not bytes).

### 2.7 The API is versioned in the path

Every route is under `/api/v1`. The waiter app, the pages and the server ship together in
one package, so `v1` can grow freely: new endpoints, new fields, new error codes. A `v2`
is only for the day an old app must keep working against a new server.

### 2.8 The database

- **A feature owns its SQL.** It is in `internal/<feature>/queries.sql`; sqlc writes the Go
  into `internal/<feature>/<feature>db/`. A feature never runs another feature's queries.
- **A feature does not import pgx.** It uses `*db.DB` for single statements, `db.Tx` inside
  a transaction, and the helpers `db.IsNoRows`, `db.IsUnique`, `db.IsForeignKey` and
  `db.IsCheck` to read an error. Generated code is the only other place pgx appears.
- **One action, one transaction.** `database.InTx(ctx, func(tx db.Tx) error { … })` commits
  when the function returns nil and undoes everything otherwise, a panic included. A
  feature that takes part in another feature's action receives that `tx` as an argument.
- **Every change a manager or the owner makes leaves an audit entry**, written by
  `audit.Log.Record(ctx, tx, entry)` inside the change's own transaction. Record takes the
  `tx`, never the database, so the entry cannot be written beside the change by mistake.
  The database refuses to change or delete an entry. The details say what changed
  (`{"name": {"from": …, "to": …}}`) and never hold a secret: Record refuses a PIN, a
  password, a phone's secret, a join code or a token.
- **The database decides who is first.** Uniqueness, "only one", and "belongs to the same
  branch" are constraints, each with a name. The code tries the write and reads the name of
  the constraint that refused it (`db.IsUnique(err, "staff_login_key")`); it does not look
  first and write after.
- **The program never migrates by itself.** `goomcafe migrate up` does. `serve` refuses to
  start on a database that is older or newer than the program.
- **The schema is changed only by a migration**, numbered in order, with a Down part that
  undoes it exactly. Tests prove both on every run.
- **Tests use a real PostgreSQL**, never a fake: `dbtest.New(t)` gives each test its own
  database.
- **The address is a secret.** It is a `logx.Secret`, and its password never reaches an
  error or a log. (When the database cannot be reached, the log names the host and the
  database, so that it is clear which one failed.) A PostgreSQL error's `Detail` is never
  logged: it repeats the row's values.

**Why:** the rules that protect money and the order of events are only as strong as the
place that enforces them. The database is the one place every request goes through.

### 2.9 Every route says who may call it

- **A route cannot be registered without a level.** Features register on an
  `access.Router`, and its first argument is the level:
  `api.Get(access.Staff, "/me", h.me)`.

  | Level | Who passes |
  |---|---|
  | `access.Public` | Anyone. No token is read |
  | `access.Guest` | A guest's phone, with its code, for its own visit |
  | `access.Staff` | Anyone logged in: a waiter, a manager or the owner |
  | `access.Manager` | A manager, or the owner |
  | `access.Owner` | The owner |

- **The token names the caller; the database decides.** On every request the guard
  (`auth.Service.Guard`) loads the person, and refuses the token when they are switched
  off, or when their role, branch or token version is not what the token says. Switching
  someone off, moving them or resetting their PIN works on their next request.
- **A guest's phone is guarded by live service** (`service.Service.Guard`): its code, a
  cookie, must hold, and its table must still have the sticker it opened. The app's guard
  sends the guest level there and the others to `auth`.
- **A handler reads the caller with `actor.Must(r.Context())`**, or a guest's phone with
  `actor.MustGuest`. Both hold IDs only. A name never travels in the context.
- **The branch comes from the login, never from the request.** A handler loads the thing,
  takes the branch from the row, and calls `access.RequireBranch(ctx, row.BranchID)`. A
  thing in another branch answers `not_found`, as if it did not exist.
- **An ID in the path is read with `access.PathID(r, "table_id")`.** One that is not a
  plain UUID answers `not_found`, exactly as an unknown one does.
- **Every change at level `manager` or `owner` leaves an audit entry, and a test proves
  it.** `app/setup_test.go` (`TestSettingUpACafe`) sets a cafe up through the real API,
  then walks the route table: each such route must have been called, and each call that
  succeeded must have added an entry by its caller. A new route of that kind fails the test
  until the scenario calls it.
- **The level is written in the contract too** (`x-access-level`), and a test compares the
  route table with it (`app/contract_test.go`). An endpoint that is built and not in the
  contract, or open to more people than the contract says, fails that test.
- **A feature's tests choose their caller** with `accesstest.As(&actor.Actor{…})`, without
  logging in.

**Why:** "who may do this?" then has one answer per route, in one list (`App.Routes`),
which the security review reads instead of hunting through handlers.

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
with `health.Add`, and answers 503 while one fails. The database's check is `"db"`. The
answer says only `ok` or `failed`; the reason goes to the log.

## 4. The life of a request

```
Caddy (HTTPS)
  └─ httpx.Observe          request ID, request logger, one access log line at the end
      └─ httpx.Recover      a panic becomes a 500 in the error format, logged with its stack
          └─ httpx.SecurityHeaders
              └─ httpx.Router              no route: 404 or 405, in the error format
                  └─ the group's middleware (NoStore, Timeout)
                      └─ the guard         the route's level: 401 without a login, 403 below it
                          └─ the handler   returns an error, or writes its answer
```

## 5. Adding a feature

`internal/system` is the smallest example. For a feature called `tables`:

1. **Write the endpoints in `contract/openapi.yaml`**, each with its `x-access-level`, and
   get them reviewed. Until they are built, list them in `notBuiltYet` in
   `app/contract_test.go`.
2. **Create `internal/tables/`** with a `Register` function:

   ```go
   package tables

   func Register(api *access.Router, database *db.DB, log *audit.Log) {
       h := &handlers{db: database, audit: log}
       api.Get(access.Staff, "/branches/{branch_id}/tables", h.list)
       api.Post(access.Manager, "/branches/{branch_id}/tables", h.create)
   }

   func (h *handlers) create(w http.ResponseWriter, r *http.Request) error {
       var req createRequest
       if err := httpx.DecodeJSON(w, r, &req); err != nil {
           return err
       }
       var v valid.Fields
       v.Range("number", req.Number, 1, 999)
       if err := v.Err(); err != nil {
           return err
       }
       branch, err := access.PathID(r, "branch_id")
       if err != nil {
           return err
       }
       if err := access.RequireBranch(r.Context(), branch); err != nil {
           return err
       }
       var table Table
       err = h.db.InTx(r.Context(), func(tx db.Tx) error {
           row, err := tablesdb.New(tx).Create(r.Context(), …)
           if err != nil {
               return err // becomes internal_error, logged with the request ID
           }
           table = tableOf(row)
           return h.audit.Record(r.Context(), tx, audit.Entry{
               Action: "table.created", ThingType: "table", ThingID: row.ID, BranchID: branch,
           })
       })
       if err != nil {
           return err
       }
       return httpx.JSON(w, http.StatusCreated, table)
   }
   ```

3. **Write its queries** in `internal/tables/queries.sql`, add an entry for it in
   `sqlc.yaml`, and run `go generate ./...`. `internal/cafe` is the example.
4. **Add one line to `app/routes.go`:** `tables.Register(api, a.db, a.audit)`.
5. **Test the handlers** with `httptest`, a chosen caller and a database of their own
   (`dbtest.New(t)`), as `staff/staff_test.go` does: every role, and another branch. Test
   the queries alone with `dbtest.New(t)`, as `cafe/queries_test.go` does.
6. **Add the new changing routes to `TestSettingUpACafe`** in `app/setup_test.go`. It fails
   until every route that changes something at level `manager` or `owner` is called there.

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

- **Addis time.** The night report needs the `Africa/Addis_Ababa` time zone. The Docker
  image carries time zones; importing `time/tzdata` makes the program carry its own.

## 8. Decisions to confirm

The backend's owner confirms these. They were made to get the skeleton working, and each is
cheap to change now and expensive later.

| Decision | Chosen | The other way |
|---|---|---|
| Module path | `goomcafe.et/server` (a name; nothing is fetched from it) | The repository's own path, once it exists. One find-and-replace. |
| Router | The standard library's, with a thin wrapper | chi. The technical design allows either. |
| One Go module per program | `server/`, and `relay/` with its own (and `fake-goomverify/`) | One module at the repository root |
| Sharing with the relay | Nothing is shared: the relay uses the standard library only, Google's sign-in included | A shared module of `apierr`, `httpx` and `logx` |
| Go version | 1.26, which the migration tool (goose 3.30) requires | An older goose on Go 1.25 |
| Migrations | Run by a command (`goomcafe migrate up`); `serve` refuses a database of another version | Run by `serve` at start |
| Queries | sqlc, per feature, pinned in `tools/go.mod` | One shared package of queries |
| IDs in Go | `github.com/google/uuid` | pgx's own `pgtype.UUID` |
| Tests and the database | A real PostgreSQL, one database per test | A fake, or one shared database |
| The token | A JWT signed with HS256 (golang-jwt, as the technical design lists), sent as `Authorization: Bearer` | A random token kept in the database |
| How long a login lasts | Until the person signs out (18 December 2026): the waiter app 10 years, the staff pages a year (a browser keeps a cookie at most 400 days), two settings (`GOOMCAFE_AUTH_TOKEN_TTL`, `GOOMCAFE_WAITER_TOKEN_TTL`); earlier when the person is switched off, moved, or given a new PIN or password | Until the phone is removed |
| The pages' login | A cookie, `goomcafe_login`, as plan point 3 suggests: the open line (`GET /events`) cannot send a header. The waiter app sends its token as a header | A header only |
| A manager on a waiter's route | Passes, and so does the owner. Plan point 4 is still open | Waiters only |
| Password and PIN hashes | bcrypt, cost 10 | A higher cost, or argon2 |
| The first owner | `goomcafe setup`, which prints a made password once. Plan point 1 | A first-run page |
| Validation status | 422 `validation_failed`, with `fields` | 400 |
| Unknown JSON fields | Refused | Ignored |
| Contract format | OpenAPI 3.0.3, the widest support in Dart and TypeScript generators | 3.1 |
