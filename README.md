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
| [`deploy/cafe/`](deploy/cafe) | A cafe's server: the package, `goomcafe-install`, `goomcafe-update`, the backups and the restore, on Ubuntu 24.04 | [`deploy/cafe/README.md`](deploy/cafe/README.md) |
| [`deploy/test/`](deploy/test) | The test server: Docker Compose, Caddy with HTTPS, the core, PostgreSQL, the fake, the relay. Runs on a developer's machine for now | [`deploy/test/README.md`](deploy/test/README.md) |
| [`docs/`](docs) | The backend plan: six phases, B1 to B6, with each task's "done when" | [`docs/BACKEND-PLAN.md`](docs/BACKEND-PLAN.md) |
| [`.github/`](.github) | The pull request template | — |

The design documents (the decisions, the technical design, the build plan) are in the `docs/`
folder of the `goomcafe-app` repository. The work is tracked in Linear, team **GOO**.

## How work reaches `main`

1. **One Linear task, one branch:** `goo-<number>-<a-few-words>`, from `main`.
2. **Contract first.** A new endpoint goes into `contract/openapi.yaml` before its code.
3. **A pull request** with the template's checklist filled in. Its title starts with the task:
   `GOO-123: areas, tables and sticker codes`.
4. **One review, then a squash merge.** Abreham reviews Bethe's and Bisrat Beriso's server work;
   Bethe reviews Abreham's. While one person covers another's tasks, a pull request is merged once
   it is ready and reviewed afterwards; a change the reviewer wants comes as a new pull request.
5. **Never** push straight to `main`, rewrite its history, merge a red pull request, or commit a
   password, key or `.env` file.

## The checks

There is no CI: GitHub Actions is off since 12 December 2026, and the local `ci/check.sh` was
removed on 13 December 2026. Each part still has its own tests, run by hand while working: the
server's in [`server/README.md`](server/README.md), the contract's in
[`contract/README.md`](contract/README.md), the test server's scripts in
[`deploy/test/README.md`](deploy/test/README.md), and the install, update, backup and restore test,
[`deploy/cafe/test/run.sh`](deploy/cafe/test/run.sh). The last `ci/check.sh` is in the history
(`git show 6871bec:ci/check.sh`), and GitHub's workflows before it
(`git show 91003fa:.github/workflows/ci.yml`).

## Protecting `main`

GitHub protects a branch of a private repository only on a paid plan, so the rules above are kept
by habit. The ruleset to import with a paid plan is in the history
(`git show 6871bec:.github/rulesets/main.json`).
