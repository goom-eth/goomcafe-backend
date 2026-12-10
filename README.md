# Goom Cafe backend

The server of Goom Cafe: one Go program per cafe, which the waiter app, the staff pages and the
guest pages talk to, and the API contract they share.

## What is here

| Folder | What | Read first |
|---|---|---|
| [`server/`](server) | The Go core | [`server/README.md`](server/README.md) to run it, [`server/ARCHITECTURE.md`](server/ARCHITECTURE.md) before adding to it |
| [`contract/`](contract) | The API contract (OpenAPI 3.0), the clients generated from it, and a mock of it. Every endpoint is written here before it is built | [`contract/README.md`](contract/README.md) |
| [`fake-goomverify/`](fake-goomverify) | A fake of Goom Verify's partner API, so nobody needs real bank receipts to build or test | [`fake-goomverify/README.md`](fake-goomverify/README.md) |
| [`relay/`](relay) | The buzz relay: takes a buzz from a cafe's server and hands it to Google, which wakes the waiter's locked phone | [`relay/README.md`](relay/README.md) |
| [`deploy/test/`](deploy/test) | The test server: Docker Compose, Caddy with HTTPS, the core, PostgreSQL, the fake, the relay. Runs on a developer's machine for now | [`deploy/test/README.md`](deploy/test/README.md) |
| [`docs/`](docs) | The backend plan: six phases, B1 to B6, with each task's "done when" | [`docs/BACKEND-PLAN.md`](docs/BACKEND-PLAN.md) |
| [`.github/`](.github) | CI, the pull request template, and the rules for `main` | Below |

The design documents (the decisions, the technical design, the build plan) are in the `docs/`
folder of the `goomcafe-app` repository. The work is tracked in Linear, team **GOO**.

## How work reaches `main`

1. **One Linear task, one branch:** `goo-<number>-<a-few-words>`, from `main`.
2. **Contract first.** A new endpoint goes into `contract/openapi.yaml` before its code.
3. **A pull request** with the template's checklist filled in. Its title starts with the task:
   `GOO-123: areas, tables and sticker codes`.
4. **CI must pass:** the check **All checks pass**.
5. **One review, then a squash merge.** Abreham reviews Bethe's and Bisrat Beriso's server work;
   Bethe reviews Abreham's. While one person covers another's tasks, a pull request is merged once
   CI passes and reviewed afterwards; a change the reviewer wants comes as a new pull request.
6. **Never** push straight to `main`, rewrite its history, merge a red pull request, or commit a
   password, key or `.env` file.

## CI

[`.github/workflows/ci.yml`](.github/workflows/ci.yml) is the one entry point. On every pull
request and every push to `main` it:

1. checks the workflow files themselves (actionlint);
2. works out which parts changed, and runs only their checks (every part runs on `main`, and
   when CI itself changed);
3. ends with **All checks pass**, which fails when any part that ran failed.

| Part | Runs when these change | Its checks |
|---|---|---|
| server | `server/`, `contract/` | [`server.yml`](.github/workflows/server.yml): format, tidy modules, vet, generated queries, tests against PostgreSQL 16 with the race detector, build, a smoke test of the program, the Docker image |
| contract | `contract/` | [`contract.yml`](.github/workflows/contract.yml): both contracts are valid (Redocly), the Dart client and the TypeScript types generate and compile, the mock answers |
| deploy | `deploy/`, `server/`, `fake-goomverify/`, `relay/` | [`deploy.yml`](.github/workflows/deploy.yml): the whole test server starts from `deploy/test`, and answers over HTTPS with its certificate trusted: `/readyz`, a login, `/me` |
| fake-goomverify | `fake-goomverify/`, `contract/` | [`fake-goomverify.yml`](.github/workflows/fake-goomverify.yml): format, tidy, vet, tests with the race detector (every answer, and the partner contract), the image builds and answers |
| relay | `relay/` | [`relay.yml`](.github/workflows/relay.yml): format, tidy, vet, tests with the race detector (who may send, each answer, Google's sign-in against a fake), the image takes a buzz and refuses an unknown key |

## Protecting `main`

GitHub protects a branch of a private repository only on a paid plan ("Upgrade to GitHub Pro or
make this repository public"). Until then the rules above are kept by habit.

With a paid plan, import the rules from this repository: **Settings → Rules → Rulesets → New
ruleset → Import a ruleset →** [`.github/rulesets/main.json`](.github/rulesets/main.json). They
ask for a pull request with one approval and its conversations resolved, squash merges only, and
the check **All checks pass**; and they forbid force pushes and deleting `main`. While one person
covers another's tasks, add that person to the ruleset's bypass list, and take them off again
afterwards.
