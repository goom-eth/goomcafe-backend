# The Goom Cafe API contract

[`openapi.yaml`](openapi.yaml) is every endpoint of a cafe's server, in OpenAPI 3.0: its path,
who may call it (`x-access-level`), what it takes, what it answers, and its error codes. The waiter
app, the staff pages and the guest page are built from it, and the server is tested against it.

**[`partner-v1.yaml`](partner-v1.yaml)** is the other contract: Goom Verify's partner API, which a
cafe's server calls to check a payment receipt. It is a draft that Goom Verify builds (GOO-108,
GOO-128, GOO-155); the fake Goom Verify ([`fake-goomverify/`](../fake-goomverify)) answers it today
and is tested against it. Version 1 never changes once it is released.

## The rules

- **Contract first.** An endpoint is written here, and reviewed, before it is built. Until the
  server has it, it is listed in `notBuiltYet` in `server/internal/app/contract_test.go`; that test
  fails when the server and the contract disagree.
- **Each phase writes the next phase's contract** (the backend plan, `docs/BACKEND-PLAN.md`), so the
  app and the pages build against the mock while the server builds the real thing.
- **`info.version`** goes up with every change that a client sees. The Dart package takes the same
  version.

## The clients: generated, never typed by hand

| For | What | Made with |
|---|---|---|
| The waiter app | The Dart package `goomcafe_api` | OpenAPI Generator 7.28.0, generator `dart` (the app's version) |
| The staff pages and the guest page | The TypeScript types `goomcafe-api.d.ts` | openapi-typescript 7.13.0 |

**CI makes them on every change to the contract** and checks that both compile. Each run keeps
them for 90 days as its artifact **goomcafe-api-clients**. The latest ones from `main`:

```
id=$(gh run list --repo goom-eth/goomcafe-backend --workflow ci --branch main --status success --limit 1 --json databaseId --jq '.[0].databaseId')
gh run download "$id" --repo goom-eth/goomcafe-backend --name goomcafe-api-clients --dir goomcafe-api-clients
```

Or make them yourself, with Docker and Node: `contract/tools/generate.sh [out]`. The versions are
pinned, so the same contract always gives the same code.

**The waiter app** can also keep generating its own copy with its `tool/generate_api.ps1`: point
it at this file instead of its draft (`docs/contract/goomcafe-waiter-api.yaml` in the app's
repository). The generator and its version are the same, so the code is the same.

## The mock

A server that answers every endpoint with the contract's examples, for building a screen before the
real endpoint exists:

```
docker compose -f contract/compose.yaml up -d
curl http://127.0.0.1:4010/meta
```

**Its base address is `http://127.0.0.1:4010`, where the real server's is
`https://<server>/api/v1`**: the mock serves the paths at its root. Give the app or the page that
address as its server.

It is [Prism](https://github.com/stoplightio/prism). It refuses a request the contract does not
allow, and says why, which also checks the app's requests. It keeps no data. After a change to the
contract: `docker compose -f contract/compose.yaml restart`. Another port:
`GOOMCAFE_MOCK_PORT=4011`.

## What CI checks

[`.github/workflows/contract.yml`](../.github/workflows/contract.yml), on every pull request that
touches `contract/`:

1. **Both contracts are valid:** Redocly CLI with its recommended rules ([`redocly.yaml`](redocly.yaml)).
   An error fails; a warning is shown.
2. **The clients generate and compile:** `dart analyze` on the Dart package, `tsc --strict` on the
   types.
3. **The mock answers:** a public endpoint, a login, an endpoint behind the login, and a refusal.

The server's own check of the contract, its routes against the contract's, runs with the server's
tests.
