# Goom Cafe server

The Goom Cafe core: one Go program per cafe. It serves the API, and will serve the open
lines, the guest pages, the staff pages and the waiter app, and run the background jobs.

- **How it is built and why:** [ARCHITECTURE.md](ARCHITECTURE.md). Read it before adding
  a feature.
- **The API contract:** [`../contract/openapi.yaml`](../contract/openapi.yaml).

It needs **Go 1.25 or newer** and nothing else yet. There are no third-party packages.

## Run it

```
cd server
go run ./cmd/goomcafe
```

Then, from another terminal:

```
curl http://localhost:8080/healthz         {"status":"ok"}
curl http://localhost:8080/api/v1/meta     the server's name, version and clock
curl http://localhost:8080/api/v1/nothing  an error, in the error format
```

Stop it with Ctrl+C. It finishes the requests in flight first.

## Test it

```
go vet ./...
go test ./...
go test -race ./...
```

`go test ./...` starts the real server on a free port and calls it, so a green run means
"the server starts and errors come back in the agreed format".

On Windows, `go test -race` needs a C compiler (for example MSYS2's gcc). If it fails to
build from Git Bash, run it from PowerShell.

## What CI should run

From the `server/` folder, on every pull request:

```
test -z "$(gofmt -l .)"
go vet ./...
go test -race -count=1 ./...
go build ./cmd/goomcafe
```

## Settings

Settings are environment variables that start with `GOOMCAFE_`. Every one has a default,
so the server runs with none set.

| Variable | Default | Meaning |
|---|---|---|
| `GOOMCAFE_ENV` | `dev` | Where it runs: `dev`, `test` or `prod` |
| `GOOMCAFE_HTTP_ADDR` | `:8080` | The address it listens on |
| `GOOMCAFE_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `GOOMCAFE_LOG_FORMAT` | `text` in dev, `json` elsewhere | `text` or `json` |
| `GOOMCAFE_REQUEST_TIMEOUT` | `30s` | The longest one normal API request may take |
| `GOOMCAFE_SHUTDOWN_TIMEOUT` | `20s` | How long it waits for requests in flight when stopping |

- **On your machine:** copy `.env.example` to `.env` and edit it. The server reads `.env`
  at start. A variable set in your shell wins over the file. `.env` is ignored by git.
- **A wrong value stops the server at start**, with a message that names every variable
  that is wrong.
- **A variable that starts with `GOOMCAFE_` but is not a setting** gets a warning at start.
  It is almost always a spelling mistake.

## Commands

```
goomcafe serve         run the server (the default)
goomcafe version       print the version
goomcafe healthcheck   ask a running server whether it is alive (exit code 0 = alive)
```

## Build a release program

```
go build -trimpath -ldflags "-s -w -X goomcafe.et/server/internal/platform/buildinfo.Version=0.1.0" -o bin/goomcafe ./cmd/goomcafe
```

## Docker

```
docker build -t goomcafe-server --build-arg VERSION=0.1.0 .
docker run --rm -p 8080:8080 goomcafe-server
```

The image holds only the program. It has no shell and does not run as root. Its health
check is the program's own `healthcheck` command.

## Working on the pages or the app against this server

Do not call the server from another origin in the browser. In development, let Vite
forward `/api` and `/events` to `http://localhost:8080` (its `server.proxy` setting). On
a server, Caddy puts the pages and the API on one address. The server therefore sends no
CORS headers, on purpose: it is part of what protects guests' requests.
