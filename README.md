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
| [`ci/`](ci) | The checks, run on a developer's machine before every push: [`ci/check.sh`](ci/check.sh) | Below |
| [`.github/`](.github) | The pull request template, and the rules for `main` | Below |

The design documents (the decisions, the technical design, the build plan) are in the `docs/`
folder of the `goomcafe-app` repository. The work is tracked in Linear, team **GOO**.

## How work reaches `main`

1. **One Linear task, one branch:** `goo-<number>-<a-few-words>`, from `main`.
2. **Contract first.** A new endpoint goes into `contract/openapi.yaml` before its code.
3. **A pull request** with the template's checklist filled in. Its title starts with the task:
   `GOO-123: areas, tables and sticker codes`.
4. **The checks must pass:** `ci/check.sh` ends with **All checks pass**.
5. **One review, then a squash merge.** Abreham reviews Bethe's and Bisrat Beriso's server work;
   Bethe reviews Abreham's. While one person covers another's tasks, a pull request is merged once
   the checks pass and reviewed afterwards; a change the reviewer wants comes as a new pull request.
6. **Never** push straight to `main`, rewrite its history, merge a red pull request, or commit a
   password, key or `.env` file.

## The checks

GitHub Actions is off since 12 December 2026: the account cannot pay for its minutes. The same
checks run on a developer's machine, with [`ci/check.sh`](ci/check.sh), before every push to
`main`. It needs Docker, Node, curl, openssl, git and GNU tar, and runs in Git Bash on Windows as on Linux and
macOS. Go runs in Docker, on Linux, as it did on GitHub's runner, so the race detector works on
Windows too. It ends with **All checks pass**, or stops at the first check that fails.

```
ci/check.sh                     every part: run this before pushing to main
ci/check.sh server contract     only some parts, while working
```

| Part | Run it when these change | Its checks |
|---|---|---|
| server | `server/`, `contract/`, `fake-goomverify/` | format, tidy modules, vet, generated queries, tests against PostgreSQL 16 and the fake Goom Verify with the race detector, build, a smoke test of the program on a new database, the Docker image |
| contract | `contract/` | both contracts are valid (Redocly), the Dart client and the TypeScript types generate and compile, the mock answers |
| deploy | `deploy/`, `server/`, `fake-goomverify/`, `relay/` | the whole test server starts from `deploy/test`, answers over HTTPS with its certificate trusted (`/readyz`, a login, `/me`), holds phase B5's stock examples through the API, stores its two keys sealed, and holds the rush hour (GOO-27): 40 tables and 6 waiters, 5 minutes at 10 times the speed, 95% of the answers inside 300 ms and 99% inside 1 second, every event on the staff's lines within 1 second |
| install | `deploy/cafe/`, `server/` | a stand-in for a new Ubuntu 24.04 server becomes a running cafe with `goomcafe-install` (Docker installed, HTTPS answering, the owner logs in, the first backup made), refuses a second install, stays on its version with its data when an update's migration fails, and is updated with two migrations, keeping its data. Its nightly backup runs, encrypted, photos included; then it is switched off, and a second new server is restored from the backups with the last change, the owner's password and the photo. About ten minutes |
| fake | `fake-goomverify/`, `contract/` | format, tidy, vet, tests with the race detector, the image builds and answers |
| relay | `relay/` | format, tidy, vet, tests with the race detector, the image takes a buzz and refuses an unknown key |

Everything it starts is its own (`goomcafe-ci-...`, on ports of its own) and is removed at the
end: the development database and a test server already running are not touched. Only two
volumes stay, `goomcafe-ci-gomod` and `goomcafe-ci-gocache`, so that the next run is faster.

The workflows GitHub ran are in the history (`git show 91003fa:.github/workflows/ci.yml`), for
the day the account can pay again.

## Protecting `main`

GitHub protects a branch of a private repository only on a paid plan ("Upgrade to GitHub Pro or
make this repository public"). Until then the rules above are kept by habit.

With a paid plan, import the rules from this repository: **Settings → Rules → Rulesets → New
ruleset → Import a ruleset →** [`.github/rulesets/main.json`](.github/rulesets/main.json). They
ask for a pull request with one approval and its conversations resolved, and squash merges only;
and they forbid force pushes and deleting `main`. While one person
covers another's tasks, add that person to the ruleset's bypass list, and take them off again
afterwards.
