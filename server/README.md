# Goom Cafe server

The Goom Cafe core: one Go program per cafe. It serves the API, and will serve the open
lines, the guest pages, the staff pages and the waiter app, and run the background jobs.

- **How it is built and why:** [ARCHITECTURE.md](ARCHITECTURE.md). Read it before adding
  a feature.
- **The API contract:** [`../contract/openapi.yaml`](../contract/openapi.yaml).

It needs **Go 1.26 or newer** and **PostgreSQL 16**. On your machine the database runs in
Docker, from `compose.yaml`.

## Run it

```
cd server
docker compose up -d                  the development database (PostgreSQL 16, on 127.0.0.1:5432)
go run ./cmd/goomcafe migrate up      create its tables
go run ./cmd/goomcafe setup -cafe "Test Cafe" -calendar ethiopian -vat 15 -owner "Test Owner" -phone 0911234567
go run ./cmd/goomcafe                 the server
```

`setup` creates the cafe and its owner, once, and prints the owner's first password. Keep
it: it is shown only then.

- The server never changes the database by itself. When the database is not at the
  program's version, it refuses to start and says so: run `migrate up`.
- If port 5432 is taken, start the database with `GOOMCAFE_DEV_DB_PORT=5433` set, and put
  the same port in `GOOMCAFE_DATABASE_URL`.
- To start again from nothing: `docker compose down -v` deletes the development database.

Then, from another terminal:

```
curl http://localhost:8080/healthz         {"status":"ok"}
curl http://localhost:8080/readyz          {"status":"ready","checks":{"db":"ok"}}
curl http://localhost:8080/api/v1/meta     the server's name, version and clock
curl http://localhost:8080/api/v1/nothing  an error, in the error format
```

Stop it with Ctrl+C. It finishes the requests in flight first.

To log in, and call something that needs a login:

```
curl -H 'Content-Type: application/json' -d '{"phone":"0911234567","password":"…"}' http://localhost:8080/api/v1/auth/login/owner
curl -H 'Authorization: Bearer <the token from the answer>' http://localhost:8080/api/v1/me
curl -H 'Authorization: Bearer <the token from the answer>' http://localhost:8080/api/v1/branches
```

## Test it

```
go vet ./...
go test ./...
go test -race ./...
```

`go test ./...` starts the real server on a free port and calls it, so a green run means
"the server starts and errors come back in the agreed format".

**The tests use a real PostgreSQL**, the one from `compose.yaml`:

- Each test gets a database of its own, with every migration applied and no rows
  (`dbtest.New(t)`). Tests run in parallel and never see each other's rows. Your
  development data is not touched.
- With no PostgreSQL running, those tests are **skipped** on your machine and **fail** in
  CI (where `CI` is set), so a missing database cannot hide there. `go test -v` shows what
  was skipped.
- The test databases are named `goomcafe_t_…` and are dropped when their test ends. One
  `goomcafe_tpl_…` database stays: the template they are copied from. Old ones are removed
  by later runs.
- To use another PostgreSQL, set `GOOMCAFE_TEST_DATABASE_URL`. Its user must be allowed to
  create databases.

**The Goom Verify client's tests also run against the fake Goom Verify**
([`fake-goomverify/`](../fake-goomverify/README.md)), when `GOOMCAFE_TEST_GOOMVERIFY_URL`
names it. Like the database, they are skipped on your machine without it and fail in CI:

```
cd ../fake-goomverify && go run ./cmd/fake-goomverify          in another terminal
GOOMCAFE_TEST_GOOMVERIFY_URL=http://127.0.0.1:8090 go test ./internal/goomverify/
```

On Windows, `go test -race` needs a C compiler (for example MSYS2's gcc). If it fails to
build from Git Bash, run it from PowerShell.

## The database

### Migrations

The schema is the SQL files in [`migrations/`](migrations/), applied in the order of their
numbers. They are built into the program, so a release carries the exact schema it needs.

```
goomcafe migrate status   list the migrations and which are applied
goomcafe migrate up       apply the ones that are missing
goomcafe migrate down     undo the newest one; it deletes data, and is refused in prod
```

To add one:

1. Create `migrations/000NN_what_it_does.sql` with the next number, an `-- +goose Up` part
   and an `-- +goose Down` part that undoes it exactly.
2. Run `go test ./migrations/`. It applies every migration to an empty database, undoes
   them one by one, applies them again, and fails if anything is left behind or differs.
3. Add tests for the rules the new tables enforce, next to the ones in
   `migrations/migrations_test.go`.

Two people who add a migration at the same time pick the same number. The second one to
merge renumbers; a test fails until they do. Once a migration has reached an installation
it is never edited: a correction is a new migration.

### Queries

Queries are plain SQL, and [sqlc](https://sqlc.dev) writes the Go for them. Each feature
keeps its own:

```
internal/cafe/queries.sql     the SQL you write
internal/cafe/cafedb/         the Go that sqlc writes from it; never edit it
```

After changing a query or a migration:

```
go generate ./...
```

- sqlc is pinned in `tools/go.mod` and built on first use; nothing is installed. The first
  build takes a few minutes. If it fails with a cgo error (it does from Git Bash on
  Windows), set `CGO_ENABLED=0` and run it again.
- To check without changing anything: `go tool -modfile=tools/go.mod sqlc diff`. In
  PowerShell, put the flag in quotes: `go tool "-modfile=tools/go.mod" sqlc diff`.
- To give a feature its own queries, copy the entry under `sql:` in `sqlc.yaml`.
- IDs are `uuid.UUID`, times are `time.Time` in UTC, money is `int64` cents, and a column
  that may be NULL is a pointer.

## Checking it

From the `server/` folder, with a PostgreSQL 16 and the fake Goom Verify running:

```
gofmt -l .                                                 prints nothing when all is formatted
go mod tidy -diff                                          prints nothing when go.mod is tidy
go vet ./...
CGO_ENABLED=0 go tool -modfile=tools/go.mod sqlc diff      fails when generated code is out of date
go test -race -count=1 ./...
go build ./cmd/goomcafe
```

With `CI=true`, a test that cannot reach the database fails instead of being skipped. (`-race`
needs a C compiler: on Windows, run the tests in the Go image, `golang:1.26-bookworm`, which has
one.)

One test, `internal/app/contract_test.go`, compares the server's routes and their levels
with `contract/openapi.yaml`. A pull request that adds an endpoint to the contract before
it is built lists it in `notBuiltYet` in that file; the one that builds it removes it.

## Settings

Settings are environment variables that start with `GOOMCAFE_`. On your machine every one
has a default, so the server runs with none set.

| Variable | Default | Meaning |
|---|---|---|
| `GOOMCAFE_ENV` | `dev` | Where it runs: `dev`, `test` or `prod` |
| `GOOMCAFE_HTTP_ADDR` | `:8080` | The address it listens on |
| `GOOMCAFE_PUBLIC_URL` | `http://localhost:8080` in dev; **required** in test and prod | The cafe's own address, as guests' phones reach it: `https://entoto.goomcafe.et`. Every table's sticker opens it, followed by `/t/` and the table's code |
| `GOOMCAFE_DATA_DIR` | `data` (in the folder the server starts in) in dev; **required** in test and prod | The folder of the files the server keeps: the menu's photos, in its folder `photos`; and the waiter app, in its folder `app` (the APK and the `latest.json` the app's `tool/build_cafe.ps1` writes, put there by goomcafe-update; `GET /api/v1/app/latest` answers from it, and the APK is served at `/app/<file>`). It must outlive the server: in Docker, a volume on `/data`. Back it up with the database |
| `GOOMCAFE_TRUSTED_PROXY` | none in dev; **required** in test and prod | Where Caddy is: addresses or ranges, separated by commas (`172.29.68.10`, `10.0.0.0/8`), or `none`. Only a request from one of them is believed when it names the client in `X-Real-IP`. The limits per address need it: behind Caddy without it, every client would share Caddy's address |
| `GOOMCAFE_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `GOOMCAFE_LOG_FORMAT` | `text` in dev, `json` elsewhere | `text` or `json` |
| `GOOMCAFE_REQUEST_TIMEOUT` | `30s` | The longest one normal API request may take |
| `GOOMCAFE_SHUTDOWN_TIMEOUT` | `20s` | How long it waits for requests in flight when stopping |
| `GOOMCAFE_DATABASE_URL` | the database of `compose.yaml` in dev; **required** in test and prod | `postgres://user:password@host:5432/database`. A secret: it is never logged |
| `GOOMCAFE_DB_MAX_CONNS` | `10` | The largest number of database connections kept open |
| `GOOMCAFE_AUTH_KEY` | a public key in dev; **required** in test and prod | Signs the login tokens; at least 32 characters. A secret: whoever has it can log in as anyone, and changing it logs everyone out. Make one with `openssl rand -base64 48` |
| `GOOMCAFE_AUTH_TOKEN_TTL` | `8760h` (a year) | How long a staff pages' login (owner, managers) lasts by itself, from `5m` to `9600h` (400 days, the longest a browser keeps a cookie) |
| `GOOMCAFE_WAITER_TOKEN_TTL` | `87600h` (10 years: until signed out) | How long a waiter app's login lasts by itself, from `5m` to `87600h` |
| `GOOMCAFE_SECRET_KEY` | a public key in dev; **required** in test and prod | Seals the keys the server stores (below); at least 32 characters. A secret. Changing it makes them unreadable: store them again. Make one with `openssl rand -base64 48` |
| `GOOMCAFE_BUZZ_URL` | none: buzzes are off | The buzz relay's address, such as `https://buzz.goomcafe.et`. The cafe's key there is stored, below |
| `GOOMCAFE_GOOMVERIFY_URL` | none: payment checks are off | Goom Verify's address, such as `https://api.goomverify.et`; on your machine the fake's, `http://localhost:8090`. The cafe's partner key there is stored, below. Without it there are no bank tiles, and the bank accounts are kept but not sent |

- **On your machine:** copy `.env.example` to `.env` and edit it. The server reads `.env`
  at start. A variable set in your shell wins over the file. `.env` is ignored by git.
- **A wrong value stops the server at start**, with a message that names every variable
  that is wrong.
- **A variable that starts with `GOOMCAFE_` but is not a setting** gets a warning at start.
  It is almost always a spelling mistake.
- **`migrate` and `setup` read only `GOOMCAFE_ENV` and `GOOMCAFE_DATABASE_URL`;** `keys`
  reads `GOOMCAFE_SECRET_KEY` too. None is given the signing key, because none has a use for
  it.
- **The database's password is never printed.** When the database cannot be reached, the
  log names the host and the database, so that you can see which one failed.

Three more variables are read by the tools, not by the server: `GOOMCAFE_TEST_DATABASE_URL`
and `GOOMCAFE_TEST_GOOMVERIFY_URL` (the tests), and `GOOMCAFE_DEV_DB_PORT` (`compose.yaml`).

### The stored keys

The cafe's two keys to the outside are not settings. They are typed on the server once, and
kept in the database sealed with `GOOMCAFE_SECRET_KEY` (AES-256-GCM), so that a copy of the
database does not give them away:

```
goomcafe keys set goomverify     the cafe's partner key at Goom Verify, for payment checks
goomcafe keys set buzz           the cafe's key at the buzz relay
goomcafe keys status             which are stored, never their values
```

`set` reads the key from standard input: type or paste it and press Enter, or pipe it in. A key
stored while the server runs is used from the next check or buzz on. On your machine the local
relay's key is `dev-buzz-key-for-this-machine-only`:
`echo dev-buzz-key-for-this-machine-only | go run ./cmd/goomcafe keys set buzz`.

## Commands

```
goomcafe serve            run the server (the default)
goomcafe migrate up       bring the database to this program's version
goomcafe migrate status   list the migrations and which are applied
goomcafe migrate down     undo the newest migration; it deletes data (never in prod)
goomcafe setup            create the cafe and its owner, once; "goomcafe setup -h" lists what it asks
goomcafe keys             store the cafe's keys to Goom Verify and the buzz relay; "goomcafe keys -h"
goomcafe stickers         write a branch's sticker sheet, a PDF: "goomcafe stickers BRANCH > stickers.pdf"
goomcafe version          print the version
goomcafe healthcheck      ask a running server whether it is alive (exit code 0 = alive)
```

## Build a release program

```
go build -trimpath -ldflags "-s -w -X goomcafe.et/server/internal/platform/buildinfo.Version=0.1.0" -o bin/goomcafe ./cmd/goomcafe
```

## Docker

```
docker build -t goomcafe-server --build-arg VERSION=0.1.0 .
docker run --rm -e GOOMCAFE_DATABASE_URL=… goomcafe-server migrate up
docker run --rm -e GOOMCAFE_DATABASE_URL=… goomcafe-server setup -cafe … -calendar … -vat … -owner … -phone …
docker run --rm -i -e GOOMCAFE_DATABASE_URL=… -e GOOMCAFE_SECRET_KEY=… goomcafe-server keys set goomverify
docker run --rm -e GOOMCAFE_DATABASE_URL=… -e GOOMCAFE_AUTH_KEY=… -e GOOMCAFE_SECRET_KEY=… -e GOOMCAFE_PUBLIC_URL=… -e GOOMCAFE_TRUSTED_PROXY=… -e GOOMCAFE_DATA_DIR=/data -v goomcafe-data:/data -p 8080:8080 goomcafe-server
```

The image holds only the program, with the migrations inside it. It has no shell and does
not run as root. Its health check is the program's own `healthcheck` command. It runs as
`prod`, so it does not start without `GOOMCAFE_DATABASE_URL`, `GOOMCAFE_AUTH_KEY`,
`GOOMCAFE_SECRET_KEY`, `GOOMCAFE_PUBLIC_URL`, `GOOMCAFE_TRUSTED_PROXY` and
`GOOMCAFE_DATA_DIR`. Its `/data` folder
belongs to the user it runs as, so a volume mounted there can be written.

To reach the development database from a container on your machine, use the host
`host.docker.internal` in the address instead of `127.0.0.1`.

## Working on the pages or the app against this server

Do not call the server from another origin in the browser. In development, let Vite
forward `/api` and `/events` to `http://localhost:8080` (its `server.proxy` setting). On
a server, Caddy puts the pages and the API on one address. The server therefore sends no
CORS headers, on purpose: it is part of what protects guests' requests.
