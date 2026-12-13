# Goom Cafe backend: the plan in six phases

This plans the Goom Cafe backend from the skeleton to the pilot. It does two things:

1. It **classifies** the whole backend into ten classes of work (section 2).
2. It **builds** them in six phases. Each phase has its data, its API, its rules, its tests and
   its exit (sections 4 to 9).

**What "the backend" is.** The Go core in `server/`, its API contract in `contract/`, and its
connections to our two services: Goom Verify (payment checks) and the buzz relay. The relay and
the fake Goom Verify are small services beside the core. The Goom Verify partner API is built in
the Goom Verify repositories; here it is a dependency with a gate.

**How this fits the other documents.**

- It follows the decisions, the system design, the technical design and the build plan. Where
  they disagree with this file, they win; correct this file.
- It does not replace the sprint plan. The six backend phases sit on the same 21 sprints, and no
  Linear issue moves. Each phase lists its issues, and section 12 shows them all by class.
- [`server/ARCHITECTURE.md`](../server/ARCHITECTURE.md) says how the code is organised. This file
  says what is built, in which order, and what must be true before moving on.

**Phases are ordered, not dated.** A phase ends when its exit list is ticked and its demo works on
the test server.

**Status.** Phase B1 has started: the skeleton is built (GOO-11).

## Contents

1. [The six phases at a glance](#1-the-six-phases-at-a-glance)
2. [Classification: what the backend is made of](#2-classification-what-the-backend-is-made-of)
3. [The standard every phase is held to](#3-the-standard-every-phase-is-held-to)
4. [Phase B1 · Foundations](#4-phase-b1--foundations)
5. [Phase B2 · Cafe setup](#5-phase-b2--cafe-setup)
6. [Phase B3 · Live service](#6-phase-b3--live-service)
7. [Phase B4 · Money](#7-phase-b4--money)
8. [Phase B5 · Stock, ratings and reports](#8-phase-b5--stock-ratings-and-reports)
9. [Phase B6 · Hardening, release and pilot](#9-phase-b6--hardening-release-and-pilot)
10. [Gates and the critical path](#10-gates-and-the-critical-path)
11. [Points to settle](#11-points-to-settle)
12. [Every backend task, by class and phase](#12-every-backend-task-by-class-and-phase)

---

## 1. The six phases at a glance

The backend phases are numbered **B1 to B6**, so that they are not confused with the product
phases 0 to 7 of the sprint plan.

| Phase | Name | When it ends, the backend can… | Product phase | Sprints |
|---|---|---|---|---|
| **B1** | Foundations | start, store data, log each role in, and answer every other part on the test server | 0 | 1–2 |
| **B2** | Cafe setup | hold a whole cafe: branches, staff, phones, tables, stickers, menus and shifts | 1 | 3–5 |
| **B3** | Live service | carry an order from the guest's tap to the waiter's confirmation, live, with buzzes and the safety net | 2 | 6–9 |
| **B4** | Money | settle and close tables: bank-checked, cash, not checked, split and together | 3 | 10–12 |
| **B5** | Stock, ratings and reports | follow stock, collect ratings, and give the owner numbers that balance | 4 and 5 | 13–16 |
| **B6** | Hardening, release and pilot | be installed, updated, restored and trusted in a real cafe | 6 and 7 | 17–21 |

Two rules shape the order:

- **Each phase ends by writing the next phase's API contract.** The waiter app and the pages then
  build against a mock while the server builds the real thing.
- **Each phase leaves a hook for the next, and never needs rebuilding.** Confirming an order (B3)
  already calls "take stock", which does nothing until B5 plugs stock in.

```
B1 Foundations ──► B2 Cafe setup ──► B3 Live service ──► B4 Money ──► B5 Stock, ratings, reports ──► B6 Release and pilot
   database          branches           events             payments      stock on confirmation          security pass
   logins            staff, phones      orders             receipts      ratings                        install, update
   contract 1        tables, menus      requests           pay together  night report                   backups, package
                     shifts             safety net, buzz   bank accounts owner numbers                  pilot
                     contract 2         contract 3         contract 4    contract 5
```

---

## 2. Classification: what the backend is made of

Every piece of the backend belongs to exactly one of ten classes. Packages are under
`server/internal/` unless another folder is named.

| Class | What it is | Packages | Main tables | Built in |
|---|---|---|---|---|
| **A · Platform** | Shared tools with no business rules | `platform/apierr`, `httpx`, `logx`, `buildinfo` (built); `platform/db`, `actor`, `clock`, `ratelimit`, `jobs`, `money`, `secretbox`, `ethcal` | — | B1, then one tool when a phase first needs it |
| **B · Identity and access** | Who is calling, and what they may do | `auth`, `devices`, `guest` | `staff` (logins), `staff_devices`, `guest_devices` | B1 to B3 |
| **C · Cafe setup** | What a manager enters once and then maintains | `cafe`, `staff`, `tables`, `menus`, `shifts` | `cafe`, `branches`, `staff`, `areas`, `tables`, `menus`, `menu_categories`, `menu_items`, `item_sizes`, `item_options`, `shifts`, `table_assignments` | B2 |
| **D · Live service** | What happens during a meal | `visits`, `orders`, `requests`, `events`, `buzz` | `table_visits`, `orders`, `order_items`, `requests`, `events` | B3 |
| **E · Money** | How a table is settled | `payments`, `receipts`, `discounts`, `paygroups`, `bankaccounts` | `payments`, `used_receipts`, `printed_receipts`, `discounts`, `pay_groups`, `bank_accounts` | B4 |
| **F · Stock and ratings** | What the kitchen used, and what guests thought | `stock`, `ratings` | `ingredients`, `recipe_lines`, `stock_movements`, `ratings`, `dish_ratings` | B5 |
| **G · Records and reports** | The trace of every change, and the owner's numbers | `audit`, `reports` | `audit_log`, the stored night reports | `audit` in B2, `reports` in B5 |
| **H · Connections** | The other systems the core talks to | `goomverify` (client), `buzz` (relay client); the services `relay/` and `fake-goomverify/`; the partner API in the Goom Verify repositories | — | fake in B1, relay in B3, Goom Verify in B4 |
| **I · Contract and quality** | The API contract, and the tests that cross features | `contract/openapi.yaml`; contract tooling; load, integration and security work | — | every phase |
| **J · Delivery and operations** | Building, installing, updating, backing up, watching, the pilot | `deploy/`, CI, the `goomcafe` commands, `web` (serves the built pages and the APK) | — | CI and the test server in B1, the rest in B6 |

### Background jobs

Jobs are not a class of their own. Each job belongs to the feature whose rule it carries, and
they all run on the one runner in `platform/jobs`.

| Job | How often | Belongs to | Phase |
|---|---|---|---|
| Group and send buzzes | every 5 s | `buzz` | B3 |
| End all-waiters alerts after 3 minutes without another tap | every 15 s | `requests` | B3 |
| Delete events older than 24 h | hourly | `events` | B3 |
| Read bank status from Goom Verify | every minute | `bankaccounts` | B4 |
| Send bank accounts that Goom Verify has not received yet | every minute, until done | `bankaccounts` | B4 |
| Remove payer names older than 30 days | daily | `payments` | B4 |
| Night report per branch | at each branch's closing time | `reports` | B5 |
| Backups | nightly, plus the write-ahead log during the day | outside the core (pgBackRest) | B6 |

### What this plan adds to the technical design

The technical design lists the tables, the jobs and the addresses. Building them needs a few
pieces it does not name. Each is small, and each is written into the technical design before it
is built (build plan, ground rule 8).

| Kind | Addition | Why | Phase |
|---|---|---|---|
| Command | `goomcafe migrate` | Runs the migrations | B1 |
| Command | `goomcafe setup` | Creates the cafe and the first owner (point 1) | B1 |
| Command | `goomcafe keys` | Stores the hidden key and the buzz key, encrypted. They are typed on the server, never sent through the API | B4 |
| Column | `staff`: a token version | A reset PIN or a move makes old tokens stop working | B1 |
| Column | `staff_devices`: the phone's own secret, as a hash | Proves that a request comes from a phone that joined | B2 |
| Column | `table_assignments`: a kind, "assigned" or "added by himself" | A waiter sees a table he added, without receiving its requests | B3 |
| Column | `orders`: the phone's own ID for the order | The same order sent twice is one order | B3 |
| Table | The buzzes waiting to be sent | A restart loses no buzz, and the grouping survives it | B3 |
| Column | `payments`: the sales part and the rounding, beside the tip | What is due, and a night report that balances | B4 |
| Column | `payments`: the payment it corrects | A moved payment is two new rows, never an edited one | B4 |
| Column | `bank_accounts`: whether Goom Verify has received it | Accounts saved while Goom Verify cannot be reached | B4 |
| Table | Each try of a payment check | Gives a repeat its first time, limits a waiter's checks, and explains a failed check at the pilot | B4 |
| Job | Send bank accounts that Goom Verify has not received | The same case | B4 |
| Column | `branches`: the closing time | The night report runs at it | B5 |
| Table | The stored night reports | The owner opens last week's report as it was produced | B5 |
| Address | `/media/…` | Serves the menu photos | B2 |

---

## 3. The standard every phase is held to

### 3.1 What "perfect" means here

Eight guarantees. Each one is proved by something that runs, not by a promise.

| # | Guarantee | How it is proved |
|---|---|---|
| 1 | **Money is exact.** Cents, never floats. Every payment is its sales part, its rounding and its tip, and nothing else. | Every money example in the design documents (870 on 860, 900 on 860, 760 printed on 860, tables 7 and 8 together) is a named test. After any sequence of payments, a settled visit owes 0 and its sales parts add up to what it owed. |
| 2 | **Nothing is lost.** A screen that drops catches up with every event it missed. | A test drops a client during service and compares what it holds after reconnecting with the database. |
| 3 | **Nobody sees another branch or another table.** | For every route, a test calls it with a login of another branch and with a guest of another table. |
| 4 | **Every manager and owner change leaves a trace.** | One test walks the route table: every changing route of level `manager` or `owner` writes an audit row. |
| 5 | **No names, receipt references or secrets in logs.** | Enforced in code (`logx`), with tests. Already built. |
| 6 | **It behaves as designed when something fails** (table below). | One test per failure. |
| 7 | **It is fast enough:** 300 open lines; a rush hour of 40 tables, 6 waiters and one order a minute per table; reports on a year of data. | The load test (B3), the rush-hour test (B6) and the report test on generated data (B5). Each needs a number (point 18). |
| 8 | **It can be brought back.** | A restore on a clean server, done before the pilot (B6). |

How the backend behaves when something fails. The rows come from the system design, section 5.
The two marked "new" are cases it does not cover.

| What fails | What the backend does | Phase |
|---|---|---|
| A phone drops for seconds | Keeps the events; the phone catches up from the last one it saw | B3 |
| A waiter does not come | Nothing by itself. The guest's second tap reminds; the third reaches all waiters | B3 |
| The buzz relay or Google | The order goes on; open apps still update; only buzzes on locked phones pause | B3 |
| The bank does not answer | Answers "try again". Retries nothing in the background | B4 |
| The bank is down | Says so at once from the bank status; the waiter takes cash or "not checked" | B4 |
| Payment checks are switched off | Only checks stop. Orders, buzzes and reports go on | B4 |
| Goom Verify cannot be reached during a check (new) | Answers "try again", as for a slow bank | B4 |
| Goom Verify cannot be reached when the owner saves bank accounts (new) | Saves them, and keeps sending until Goom Verify has them | B4 |
| The server stops | Loses nothing that was committed; restored from backup with the handover document | B6 |

### 3.2 The checklist for every backend pull request

- [ ] **Contract first.** The endpoint is in `contract/openapi.yaml`, reviewed, before the code.
- [ ] **A migration that runs up and down** on a clean database. A migration that has reached an
      installation is never edited; a correction is a new migration.
- [ ] **The branch.** The table carries `branch_id`, and every query filters by it.
- [ ] **Who may call it** is declared on the route, and tested for each role and for another branch.
- [ ] **The audit row** is written in the same transaction, for every manager or owner change.
- [ ] **The event** is written in the same transaction, for every change a screen must see.
- [ ] **Money in cents**, VAT inside the price, nothing deleted: a correction is a new row.
- [ ] **Time comes from the clock** in `platform/clock`, in UTC. Tests set the clock.
- [ ] **Errors** are returned, never written, and each new code is in the contract.
- [ ] **Logs** carry IDs only.
- [ ] **Tests:** the rule in a unit test; the queries and the transaction against a real PostgreSQL;
      every example of the task's "done when" as a named test.
- [ ] **One review**, then `main`. Abreham reviews Bethe's and Bisrat Beriso's server work;
      Bethe reviews Abreham's.

### 3.3 Design rules that span the phases

They are fixed now, so that no phase has to rebuild an earlier one. They add to the rules in
`server/ARCHITECTURE.md`, section 2.

1. **Every route declares who may call it.** The function that registers a route requires one of
   five levels, so a route without one cannot exist.

   | Level | Who passes |
   |---|---|
   | `public` | Anyone. Always limited per address |
   | `guest` | A phone with a guest code, for its own visit only |
   | `staff` | Anyone logged in, for their own branch. A waiter only from a phone that joined. These are the waiter's actions; a manager of the branch and the owner pass them too (point 4) |
   | `manager` | A manager of that branch, or the owner |
   | `owner` | The owner |

   The security pass in B6 then checks a list instead of hunting.
2. **The branch comes from the login, never from the request.** A handler takes the branch from
   the caller's login and compares it with the thing being touched. A thing in another branch
   answers `not_found`, so that its existence does not leak.
3. **One action, one transaction.** The change, its audit row and its events are committed
   together or not at all. A feature that takes part in another feature's action receives that
   transaction as an argument.
4. **Events become visible in the order of their numbers.** Two actions that finish at the same
   moment must not let event 12 appear before event 11, or a screen that has seen 12 would never
   get 11. The simplest way is a short lock, taken when an event is appended and held until the
   transaction ends. The load test checks that it does not slow service.
5. **The database decides who is first.** "This receipt is already used", "this order is already
   confirmed" and "this join code is already used" are unique constraints or conditional updates,
   never a check followed by a write.
6. **An action a phone may send twice is safe to repeat.** A guest's order, a tap and a payment
   carry an ID made by the phone. The same ID twice gives the same answer, not a second order.
7. **Calls to other systems have a time limit, and are never repeated silently when money is
   involved.** A bank check that gets no answer says "try again". Only work with no doubt about
   its meaning (sending bank accounts, sending a buzz) is repeated by a job.
8. **Stored secrets are encrypted, and never leave the server.** The hidden key and the buzz key
   are not in any API answer, any event, any log or any phone.

---

## 4. Phase B1 · Foundations

**Goal:** the server starts, stores data, logs each role in, and every other part says hello to it
on the test server.

**Product phase 0 · Sprints 1–2.** Bethe builds the core. Abreham builds the repository rules, CI,
the contract tooling, the test server and the fake Goom Verify.

### Already built

| Piece | State |
|---|---|
| The program, its commands (`serve`, `version`, `healthcheck`) and graceful stop | Built |
| Settings from `GOOMCAFE_*` variables, checked together at start | Built |
| The logger, and the "no names in logs" rule in code | Built |
| The one error format, and the general error codes | Built |
| The router, groups, a time limit per group, strict JSON bodies | Built |
| `/healthz`, `/readyz`, `GET /api/v1/meta` | Built |
| `contract/openapi.yaml` with the error format and the conventions | Built |

### What is built in this phase

| Class | Piece | Detail |
|---|---|---|
| A | `platform/db` | The connection pool (pgx). One helper that runs a function inside a transaction. The readiness check `"db"`. A helper that gives each test its own clean database. |
| A | Migrations | goose, SQL files in `server/migrations/`, built into the program. Commands: `goomcafe migrate up`, `down`, `status`. `serve` refuses to start on a database whose version it does not know, and says which command to run. |
| A | Queries | sqlc. Each feature keeps its SQL and its generated code in its own package. CI fails when the generated code is out of date. |
| A | `platform/actor` | The caller: staff ID, role, branch. Carried in the request's context, and added to the access log line as IDs. |
| B | `auth` | The two logins, the token, the login middleware, and the five levels of rule 1. |
| C | `cafe` (reading) | The cafe row, and the list of branches. |
| J | `goomcafe setup` | Creates the cafe row and the first owner. See "The first owner" below. |
| I | The phase 1 contract | Everything B2 builds. **On the critical path:** the app and the pages cannot start Sprint 3 without it. |
| I | Contract tooling | Contract checks in CI; the Dart client and the TypeScript types generated from the contract. |
| H | `fake-goomverify/` | Answers verified, not found, wrong account, old, slow, down or invalid, on demand, with a switch for each. |
| J | Repository rules, CI, the test server | A pull request and one review before `main`; CI builds and tests every part; Docker Compose and Caddy with HTTPS on the test address. |

### Data

The first migrations create the tables that B1 and B2 use. Until the first installation, a
migration can still be changed freely.

| Table | Rules the database enforces |
|---|---|
| `cafe` | Exactly one row. It holds the name, the address, the languages, the calendar and the **VAT rate**. |
| `branches` | A name; an address; active or not. |
| `staff` | The role is `owner`, `manager` or `waiter`. The owner has no branch; everyone else has exactly one. The login is unique. The password or PIN is stored only as a bcrypt hash. A **token version**, which grows when the PIN changes or the person is moved. The buzz setting, `important` by default. |
| `staff_devices`, `join_codes` | Created now, used in B2. |
| `areas`, `tables`, `menus` and their parts | Created now, used in B2. |

### API

The contract fixes the final names; this is the planned surface.

| Endpoint | Level | What |
|---|---|---|
| `POST /api/v1/auth/login/owner` | public | Phone and password |
| `POST /api/v1/auth/login/staff` | public | Code and PIN. From B2, a waiter's phone must also have joined |
| `GET /api/v1/me` | staff | Who am I: ID, role, branch |
| `GET /api/v1/branches` | staff | The owner gets every branch; the others get their own |
| `GET /api/v1/meta` | public | Built |

### Rules that must hold

- **A token names the caller; the database decides.** The token is signed and carries the staff
  ID, the role, the branch and the token version. Every request loads the staff row, and refuses
  the token when the person is inactive or when the role, the branch or the version differs.
  Deactivating someone, moving them or resetting their PIN therefore takes effect on their next
  request.
- **A token for one branch is refused on another branch.**
- **A wrong login gives one answer**, `invalid_credentials`, whether the code or the PIN is wrong.
- **The first owner.** Nobody can log in to an empty database. `goomcafe setup` creates the cafe
  and the owner, and prints the first password once. The developers, the test server and later
  `goomcafe-install` all use it.
- **The fake follows the real partner API,** answer for answer. The real one has no "already
  used" answer: the core keeps that list itself (point 5).

### New settings

| Setting | For |
|---|---|
| `GOOMCAFE_DATABASE_URL` | The database. A secret |
| `GOOMCAFE_AUTH_KEY` | Signs the tokens. A secret |

### New error codes

`invalid_credentials`.

### Tests that prove it

- Each role logs in. A token for one branch is refused on another.
- A deactivated person is refused on their next request, with the token they already hold.
- Migrations run up, down and up again on a clean database.
- `/readyz` answers 503 while the database is down, and 200 when it is back.
- Every answer of the fake Goom Verify can be triggered from a test.

### Tasks

Abreham owns every task below. **Bold** marks a task on the sprint plan's critical path.

| Issue | Task | Class | Sprint | Does | Needs | Done when |
|---|---|---|---|---|---|---|
| GOO-11 | Go project skeleton *(built; CI runs it; waits for Abreham's review)* | A | 1 | Bethe | — | The server starts locally and in CI; errors come back in the agreed format. |
| GOO-14 | PostgreSQL, migrations and queries *(built; CI runs it; waits for Abreham's review)* | A | 1 | Bethe | — | Migrations run up and down on a clean database; sqlc code is generated in CI. |
| GOO-18 | **Release the 29 waiting Goom Verify backend commits** *(in the Goom Verify repositories)* | H | 1 | Abreham | — | The commits are live in Goom Verify production with nothing broken for current users. |
| GOO-24 | **Goom Cafe repository, branch rules and CI** *(built: one CI entry point with the check "All checks pass", the pull request template, and the rules for `main` as a file to import; GitHub protects `main` only on a paid plan. From 12 Dec 2026 GitHub Actions is off, as the account cannot pay for it: the same checks ran on a developer's machine with `ci/check.sh` before every push, until it was removed too on 13 December 2026, and both stay in the history)* | J | 1 | Abreham | — | Every pull request runs CI for all parts; main is protected and green. |
| GOO-26 | **OpenAPI tooling and client generation** *(built: CI lints the contract, generates and compiles the Dart client and the TypeScript types on every change and keeps them as an artifact, and runs a mock of it)* | I | 1 | Abreham | — | A contract change regenerates both clients in CI; an invalid contract fails CI. |
| GOO-44 | **Logins for owner, managers and waiters** *(built; CI runs it; waits for Abreham's review)* | B | 2 | Bethe | — | Each role logs in; a token for one branch is refused on another branch. |
| GOO-60 | First endpoints: login, who am I, list branches *(built; CI runs it; not yet on the test server, which is GOO-68; waits for Abreham's review)* | B | 2 | Bethe | — | The three endpoints pass their tests and answer on the test server. |
| GOO-65 | **Write the phase 1 API contract** *(merged, and approved by Abreham on 2026-12-12)* | I | 2 | Bethe | — | Reviewed and approved by all four; mocks generated for the app and the web. |
| GOO-68 | **The test server** *(built in `deploy/test`, run on a developer's machine for now as Bethe chose: Compose, Caddy with HTTPS, the core, PostgreSQL, the fake; CI starts it and checks it over HTTPS)* | J | 2 | Abreham | — | All three parts answer over HTTPS on the test address. |
| GOO-71 | **The fake Goom Verify partner API** *(built: `fake-goomverify/`, its own Go module, answering the draft partner contract `contract/partner-v1.yaml` with the test receipts of GOO-130 and a switch for every answer)* | H | 2 | Abreham | — | Every answer can be triggered from a test. |

### Exit

- [x] The phase 1 contract is written and approved (by Abreham, 2026-12-12).
- [ ] The test server runs the Go core over HTTPS, and `/readyz` shows `db: ok`.
- [ ] The waiter app logs in against the test server.
- [ ] CI is green on `main`, and it runs the server's tests against a real PostgreSQL.
- [ ] The fake Goom Verify answers all its cases.

### Watch for

- **The contract is the task that blocks the others.** Send it for review in parts, from the
  start of Sprint 2.
- **The logins are built in this phase, so their open questions come first:** how long a login
  lasts (point 2), where the pages keep it (point 3), and who may do a waiter's
  actions (point 4).
- **What B2 builds must be settled in the phase 1 contract:** what "the current shift" is
  (point 8) and how a shared menu reaches a branch that already has one (point 9).
- **Logins have no limit yet.** The limit comes with B2. Until then the server holds fake data
  only.
- **Two choices wait for Abreham:** where the relay and the fake Goom Verify live
  (point 6), and the choices made for the skeleton (point 7).

---

## 5. Phase B2 · Cafe setup

**Goal:** the backend holds a whole cafe, so that a manager sets up a branch from the manager's
page without help.

**Product phase 1 · Sprints 3–5.** Bethe builds branches, staff, the audit log, tables and menus.
Bisrat Beriso builds the server side of joining a phone, the sticker sheet and shifts. Abreham
builds the Goom Verify partner API in parallel.

### What is built

| Class | Package | Detail |
|---|---|---|
| C | `cafe` | The cafe's settings (name, languages, calendar, VAT rate) and its branches. |
| C | `staff` | Add a person, reset a PIN, move to another branch, deactivate. A moved waiter sees only the new branch. |
| G | `audit` | The append-only log. One function, called inside the transaction of the change. Rows cannot be changed or deleted: the database refuses both. |
| B | `devices` | One-time join codes with a short life, shown as a QR on the manager's page. A phone that joins is registered. A removed phone is refused at once. |
| A | `platform/ratelimit` | Limits for logins and join codes. Repeated wrong PINs are slowed down. The client's address comes from Caddy's header, and only when the request really came from Caddy. |
| A | `platform/clock` | The clock that tests can set. The life of a join code is its first user. |
| C | `tables` | Areas, tables, random sticker codes. Replacing a sticker gives the table a new code, and the old one stops working at once. The printable sheet of stickers. |
| C | `menus` | A shared menu that can be given to branches; each branch's own copy; categories; items in English and (optionally) Amharic; prices that include VAT; sizes with their own price; options with an extra price that may be 0; sold out; photos. |
| C | `shifts` | Shifts per branch, and which waiter has which tables in a shift. |
| B | `guest` (first part) | `/t/<sticker code>` opens the right table's guest page, with its menu and nothing else yet. |
| J | `web` | Serves the built guest page, the built staff pages and the photos. |
| I | The phase 2 contract | Everything B3 builds. On the critical path. |

### Data

| Table | Rules the database enforces |
|---|---|
| `staff_devices` | A phone belongs to one person. It holds the phone's own secret as a hash, the Google notification token (from B3) and when it was last seen. |
| `join_codes` | Stored as a hash. Used at most once. An expiry time. |
| `areas`, `tables` | A table belongs to one branch and one area. Its sticker code is long, random and unique across the cafe. |
| `menus`, `menu_categories`, `menu_items` | A menu is shared, or belongs to one branch. An item's price is a whole number of cents, 0 or more. |
| `item_sizes`, `item_options` | A size has its own price. An option has an extra price of 0 or more. |
| `shifts`, `table_assignments` | In one shift, a table is assigned to at most one waiter. |
| `audit_log` | Who, when, which branch, which action, which thing. No update, no delete. |

### API

| Group | Endpoints | Level |
|---|---|---|
| Cafe | Read and change the settings | owner |
| Branches | Create, change, deactivate | owner |
| Staff | List, add, change, reset a PIN, move, deactivate | manager |
| Phones | Make a join code; list a branch's phones; remove a phone | manager |
| Joining | Join with a code | public, limited |
| Areas and tables | Create, change, deactivate; replace a sticker code; the sticker sheet | manager |
| Menus | The shared menu; give it to branches; the branch's copy: categories, items, sizes, options, sold out, the photo | manager |
| Shifts | Create and change shifts; set the table assignments of a shift | manager |
| Owner's own | The "Show setup tools" switch, kept with his account so that it follows him to another screen | owner |
| Guest | Read the table and its menu by sticker code | public, limited |

### Who may do what

From the decisions, sections 3 and 11.

| Action | Owner | Manager, own branch | Waiter |
|---|---|---|---|
| Create or change a branch; the cafe's settings | yes | no | no |
| Add staff, reset a PIN, deactivate | yes | yes | no |
| Move a waiter to another branch | yes | yes | no |
| Areas, tables, stickers | yes | yes | no |
| The branch's menu copy; sold out | yes | yes | no |
| Make a shared menu and give it to branches | yes | yes | no |
| Shifts and table assignments | yes | yes | no |
| Bank accounts (B4) | yes | no | no |
| Anything in another branch | yes | no | no |

### Rules that must hold

- **A join code works once and expires.** A used code and an expired code give the same answer.
- **A waiter logs in only from a phone that joined.** A removed phone is refused on its next
  request.
- **An old sticker code stops working when it is replaced.**
- **Editing a branch's menu copy changes neither the shared menu nor another branch.**
- **A photo** is checked by its content, not by its file name. It has a size limit. It is kept
  on the server's disk under a random name, not in the database.
- **Every change in this phase writes an audit row** with who and when.

### New settings

| Setting | For |
|---|---|
| `GOOMCAFE_DATA_DIR` | The folder for the photos |
| `GOOMCAFE_PUBLIC_URL` | The cafe's address, written into the sticker and join QR codes |
| `GOOMCAFE_TRUSTED_PROXY` | Where Caddy is, so that only its header is believed for the client's address |

### New error codes

`join_code_invalid`, `device_removed`, `login_taken`, `photo_not_allowed`.

### Tests that prove it

- **The setup test:** through the API only, create a branch with 12 tables, 3 waiters and a menu
  of 30 items with sizes and options, and assign the tables for a shift. This test is kept: its
  result is the starting data for the tests of B3, B4 and B5, and for the demos.
- A code used twice; a code used after its life; a removed phone.
- Repeated wrong PINs are slowed down.
- Each row of "Who may do what", for the three roles and for another branch.
- The audit test of guarantee 4.
- An oversized photo, and a file that is not a picture.

### Tasks

Abreham owns every task below. **Bold** marks a task on the sprint plan's critical path.

| Issue | Task | Class | Sprint | Does | Needs | Done when |
|---|---|---|---|---|---|---|
| GOO-86 | Branches, staff and roles *(built on the phase 1 contract, PR #6: merged after it; waits for Abreham's review)* | C | 3 | Bethe | — | Tests cover each role’s rights per branch; a moved waiter sees only the new branch. |
| GOO-87 | The audit log *(built: writing it is on main, #7; reading it, in pages, follows the phase 1 contract, #6, and GOO-86, #8; the route-table test is in #8; waits for Abreham's review)* | G | 3 | Bethe | — | Every change endpoint writes an audit row; rows cannot be edited or deleted. |
| GOO-108 | **Partner cafes in Goom Verify** *(in the Goom Verify repositories)* | H | 3 | Abreham | GOO-18 | A partner cafe can be created in Goom Verify and never appears in its reports. |
| GOO-88 | Joining a waiter phone (server side) and rate limits *(built: `server/internal/devices`, a waiter's phone in `auth`, `platform/ratelimit`; new setting `GOOMCAFE_TRUSTED_PROXY`. The numbers are proposals for Abreham: a code lasts 10 minutes; wrong logins wait after 5 per login or 20 per address, from 1 second doubling to 15 minutes; 120 requests a minute per address on routes with no login)* | B | 3 | Bisrat Beriso | — | A code works once and expires; a removed phone is refused; repeated wrong PINs are slowed down. |
| GOO-123 | Areas, tables and sticker codes *(built: `server/internal/tables`, and the guest's `GET /guest/tables/{sticker_code}` in `server/internal/guest`. Its menu stays empty until GOO-127; its limit per address comes with GOO-88. New setting `GOOMCAFE_PUBLIC_URL`)* | C | 4 | Bethe | — | An old sticker code stops working once it is replaced. |
| GOO-127 | Menus, part 1: shared menu, branch copy, items *(built: `server/internal/menus`, and the guest's menu in `server/internal/guest`. Migration 00007 links each copied row to the shared row it came from, so that giving a menu again adds only what is new (point 9))* | C | 4 | Bethe | — | Editing a branch copy changes neither the shared menu nor other branches. |
| GOO-128 | **Partner check endpoint /partner/v1/check** *(in the Goom Verify repositories)* | H | 4 | Abreham | — | Checks against real banks work on Goom Verify’s development server; nothing is written except the meter. |
| GOO-125 | Sticker sheet PDF *(built: `GET /branches/{branch_id}/stickers`, each sticker's address, tested to open its own table; and, decided by Abreham on 2026-12-13 until the manager's page is built, the command `goomcafe stickers BRANCH > stickers.pdf` on the cafe's server. Package `stickers` draws six stickers to an A4 page: the cafe's name, the QR code (go-qrcode, high error correction) and the table in the cafe's languages, with Noto Sans Ethiopic embedded for Amharic. Tested: the PDF's addresses are the list's, each QR is the encoder's module by module, and MuPDF reads it without a warning)* | C | 4 | Bisrat Beriso | — | The PDF prints and every sticker opens its own table’s guest page. |
| GOO-152 | Menus, part 2: sizes, options, sold out, photos *(built: `server/internal/menus` and `server/internal/platform/photos`. Photos are kept in `GOOMCAFE_DATA_DIR`; a replaced or removed photo's file stays, because a branch's copy may still name it)* | C | 5 | Bethe | — | An item with 2 sizes and 3 options is saved; an oversized photo is refused. |
| GOO-154 | **Write the phase 2 API contract** *(written: `contract/openapi.yaml` 0.4.0, 23 new endpoints. It follows the suggestions of points 3, 12, 13, 14, 15 and 16, each marked "Open" where it applies; approved by Abreham on 2026-12-12, as contract 0.17.1)* | I | 5 | Bethe | — | Approved by all four; mocks regenerated. |
| GOO-155 | **Partner accounts, banks, meter and limit** *(in the Goom Verify repositories)* | H | 5 | Abreham | — | Accounts update per branch; the limit refuses a flood; the meter counts correctly. |
| GOO-153 | Shifts and table assignments (server side) *(built: `server/internal/shifts`, migration 00008. A manager opens and closes a shift (point 8). Switching a table or a waiter off, or moving a waiter, takes them off every shift that is not closed)* | C | 5 | Bisrat Beriso | — | Assigning T1–T6 to a waiter for a shift is saved and logged. |

### Exit

- [ ] The setup test passes, and a manager does the same from the manager's page without help.
- [ ] A waiter joins with the QR and logs in.
- [ ] The sticker sheet prints, and each sticker opens its own table's guest page.
- [ ] Every change is in the audit log with who and when.
- [x] The phase 2 contract is approved (by Abreham, 2026-12-12).

### Watch for

- **The sticker sheet** needs either a PDF package on the server or a page that prints
  (point 10). *(Both: `goomcafe stickers` writes the PDF on the cafe's server, GOO-125.)*
- **Photos live outside the database**, so the backup in B6 must include their folder
  (point 25).
- **Version 1 of the partner API is frozen when it is released.** What it answers to a key that
  is off, over its limit or used from another address must be fixed before then
  (point 11).
- **Five questions must be answered in the phase 2 contract,** before B3 starts: which price an
  order keeps (point 12), what a refusal as "sold out" does to the menu
  (point 13), when a quiet call counts as handled (point 14), what a guest
  phone may see (point 15), and whether an open app is buzzed (point 16).

---

## 6. Phase B3 · Live service

**Goal:** the heart of service works live. A guest orders; the waiter's locked phone buzzes; the
waiter confirms; every screen updates at once. Calls, "bill please" and the safety net work, and a phone
that drops loses nothing.

**Product phase 2 · Sprints 6–9.** Bethe builds the core side. Abreham builds the buzz relay,
releases the partner API on Goom Verify staging and runs the load test.

### What is built

| Class | Package | Detail |
|---|---|---|
| D | `events` | The numbered events, written in the transaction of each change. The hub that sends them. `GET /events`: the open line. |
| D | `visits` | A table's visit: open, bill asked, settled, closed unpaid. Opened by the first confirmation. *(Built as one package, `service`, with orders, requests and the guest's phone: each of their actions changes the others in one transaction, and features never import each other.)* |
| D | `orders` | A guest's order waits; the waiter confirms it or refuses items; the waiter adds items "by mouth"; a manager cancels a confirmed item. |
| D | `requests` | Order to confirm, call waiter, bill please. Who receives each one. The safety net. |
| D | `buzz` | The waiter's setting, one buzz a minute with grouping, and sending through the relay. |
| B | `guest` (second part) | The guest phone's random code, what a guest may read, and limits per table and per phone. |
| A | `platform/jobs` | The runner for the three jobs of this phase. It starts and stops with the server. |
| H | `relay/` | The buzz relay: our Google project's key, a buzz key per cafe tied to its server's address, sending, a health check. |
| I | The phase 3 contract | Everything B4 builds. On the critical path. |
| I | The load test, and its fixes | 300 open lines on the test server. |

### How the open lines work

1. **Every change writes an event** in its own transaction: a number, the branch, the table or
   the visit, the kind, and a small body of IDs and states. An event carries no name and no
   receipt reference.
2. **Events become visible in order** (rule 4 of section 3.3).
3. **Each screen keeps one line open** on `GET /events`. The route sits outside the API group, so
   it has no time limit.
4. **The hub sends what the database holds.** After a change is committed, the hub reads the new
   events by number and sends them. What a screen receives live and what it receives when
   catching up are therefore the same rows.
5. **Each screen receives only its own part:**

   | Screen | Receives |
   |---|---|
   | Waiter | Their tables and the ones they added, plus requests that reached all waiters of their branch |
   | Branch manager | Everything in their branch |
   | Owner | Every branch |
   | Guest | Only their own visit |

6. **After a drop** the screen sends the number of the last event it saw (`Last-Event-ID`), and
   gets everything after it. Events are kept for 24 hours. A screen that was away longer is told
   to reload.
7. **A slow screen never holds the others up.** Each line has a small buffer. When it is full
   the line is closed; the screen reconnects and catches up from the database.
8. **A short "still here" line** is sent regularly, so that Caddy and phone networks keep the
   connection open. Caddy must pass `/events` through without collecting it.
9. **When the server stops**, the hub closes every line first, so stopping is quick.

### Data

| Table | Rules the database enforces |
|---|---|
| `events` | Numbered 1, 2, 3… Never changed. Deleted after 24 hours by the job. |
| `table_visits` | A table has at most one visit that is open or at the bill stage. |
| `orders`, `order_items` | An order is `waiting`, `confirmed` or `refused`. Each item keeps its size, its options and **its price**, which never changes afterwards. Who confirmed or refused, and why. A cancelled item stays, marked with who and why. The phone's own ID for an order is unique per phone. |
| `guest_devices` | A random code per guest phone, and the visit it is attached to. |
| `requests` | The kind; the table's waiter at that moment; the number of taps; the last tap; when it was reminded; when it reached all waiters; who handled it; when and why it ended. |
| `table_assignments` | A second kind: a table a waiter added themselves, for the shift. |
| The buzzes waiting to be sent | Kept in the database, so that a restart loses no buzz. |

### API

| Group | Endpoints | Level |
|---|---|---|
| Open line | `GET /events` | staff or guest |
| Guest | Send an order; read my visit; call the waiter; bill please; tap again | guest, limited |
| Tables | My tables; add a table I help at; read a visit | staff |
| Orders | Confirm an order, or all waiting orders of a table, refusing items with a reason; add items by mouth | staff |
| Requests | "Bill please" for a table; "I handled it" | staff |
| My phone | My buzz setting; my phone's notification token | staff |
| Corrections | Cancel a confirmed item; clear an alert; move a table to another waiter | manager |
| Live branch | The state of every table, waiter and request of the branch | manager |

### Rules that must hold

**Orders**

- **Every order is confirmed by a waiter**, extras too. Nothing a guest sends is real by itself.
- **Confirming is one transaction:** the order is marked with who confirmed it; a visit is opened
  if the table has none; stock is taken (from B5); the request ends; the events are written.
- **Two waiters confirm the same order at the same moment: one wins.** The other is told it is
  already handled.
- **A refused item** keeps its reason ("sold out"), and the guest's page shows it.
- **An order after "bill please"** is allowed, and is confirmed like any other.
- **A manager cancels a confirmed item**, with who and why. The item is not deleted.
- **The sales of an order go to the waiter who confirmed it.**

**Requests**

- A request goes to **the table's waiter for the current shift**. A table with no waiter sends it
  to **every waiter of the branch**, and it shows on the manager's page.
- A table a waiter **added themselves** shows on their screen. Its requests still go to the
  table's own waiter.
- When the manager **moves a table to another waiter**, its open requests go with it.
- A request **ends when its next step happens**: the order is confirmed, the bill is settled.

**The safety net.** There are no automatic timers, and the waiter taps nothing.

| The guest… | The backend… |
|---|---|
| taps Call waiter or Bill please, or waits for an order to be confirmed | tells the table's waiter. The button rests **2 minutes**: a repeat inside that time is refused, with the seconds left. |
| does not tap again | counts it as handled (point 14) |
| taps a **2nd time** | reminds the table's waiter only, and marks the request "called again" |
| taps a **3rd time** | buzzes **all waiters of the branch**, whatever their setting, and marks the table **red** for the manager |
| after the 3rd tap | The alert ends when a waiter taps "I handled it", when the manager clears it, or by itself after **3 minutes** without another tap. The guest can tap again. |

**Buzzes**

| Setting | What buzzes |
|---|---|
| All | Everything |
| **Important only (the default)** | A table's first order, and "bill please" |
| Silent | Nothing |

- **At most one buzz a minute per waiter.** The first buzzes at once. Later ones are grouped at
  the end of the minute ("3 new things"). The third tap of the safety net follows the same
  grouping.
- **The text is short, with no names and no amounts:** "Table 7: new order".
- **A buzz never blocks an order.** If the relay or Google is down, the order goes on and the
  failure is logged.
- **The relay does not look at payment.** A cafe whose checks are switched off keeps its buzzes.

**Guests**

- A guest reads **only their own visit**.
- **Limits per table and per phone** for orders and calls, so nobody can flood a waiter.
- The guest's code is a cookie that scripts cannot read and that other sites cannot send.

### New settings

| Setting | For |
|---|---|
| `GOOMCAFE_BUZZ_URL` | The buzz relay's address |
| `GOOMCAFE_BUZZ_KEY` | The buzz key, as a setting on the test server only. B4 moves it into the database, encrypted, and this setting goes away *(gone since GOO-117: the key is stored with `goomcafe keys set buzz`)* |

### New error codes

`order_already_handled`, `request_resting` (with the seconds left), `item_sold_out`,
`visit_not_open`.

### Tests that prove it

- A guest orders from a sticker code; the request reaches the right waiter, who confirms; the
  guest's line and the manager's line receive the events in order.
- A sold-out item is refused, and the guest orders another.
- All three taps, and all three endings of an alert.
- An assigned table and an unassigned one.
- Each buzz setting, and the grouping: five requests in one minute give two buzzes.
- **The drop test:** a client disconnects for 30 seconds during service, reconnects with its last
  number, and ends with exactly what the database holds.
- **The order test of rule 4:** many actions at once, and no client ever sees a number arrive
  before a smaller one.
- The same order sent twice by a phone gives one order.
- A guest of table 7 cannot read table 8.
- 300 open lines on the test server.

### Tasks

Abreham owns every task below. **Bold** marks a task on the sprint plan's critical path.

| Issue | Task | Class | Sprint | Does | Needs | Done when |
|---|---|---|---|---|---|---|
| GOO-6 | **Live updates: events and SSE** *(built: `server/internal/events` and `server/internal/platform/jobs`, migration 00009. `GET /api/v1/events` is the staff line; the guest's line comes with its login, in GOO-8. The staff pages may keep their login in a cookie (point 3), and `POST /auth/logout` ends it. A line asks again every 20 seconds whether its login holds)* | D | 6 | Bethe | GOO-154 | A client that reconnects with its last event id receives everything it missed. |
| GOO-8 | **Orders** *(built: `server/internal/service`, migration 00010: guest phones, visits, orders and their requests; `GET /guest/events`. Points 12, 13 and 15 as the contract proposes them)* | D | 6 | Bethe | — | Tests cover confirm, refuse, by mouth and cancel; prices do not change after confirmation. |
| GOO-12 | **Buzz relay, part 1** *(built: `relay/`, its own module: `POST /v1/buzzes` with a cafe's key from its server's addresses, Firebase Cloud Messaging or a stand-in, a health check)* | H | 6 | Abreham | — | The relay accepts a buzz from the test server and refuses an unknown server. |
| GOO-15 | **Partner API tests in Goom Verify** *(in the Goom Verify repositories)* | H | 6 | Abreham | — | The tests run in Goom Verify’s suite and pass. |
| GOO-32 | **Requests and routing** *(built: `server/internal/service`, migration 00011: "call the waiter" and "bill please" with the button's rest and three taps, "I handled it", a manager's clear, helping at a table, `GET /me/tables`, `GET /branches/{id}/service`; open requests follow a shift change through `shifts.Service`)* | D | 7 | Bethe | — | Tests cover assigned and unassigned tables. |
| GOO-36 | Buzz rules and sending to the relay *(built: `server/internal/buzz`, migration 00012: `GET`/`PUT /me/buzz`, `PUT /me/push-token`; the job `buzz.send` reads the events into buzzes and sends them through the relay, one a minute per waiter; `GOOMCAFE_BUZZ_URL` and `GOOMCAFE_BUZZ_KEY`)* | D | 7 | Bethe | — | Tests cover each setting and the grouping. |
| GOO-39 | **Buzz relay ready on the test server** *(Firebase project `goom-cafe` made and the relay tested against Google, 2026-12-13: `compose.google.yaml` puts the test server on it, and a token Google no longer knows is dropped. The locked phone waits for the app's Firebase part)* | H | 7 | Abreham | GOO-12 | A test buzz reaches a locked Android phone. |
| GOO-63 | **The safety net** *(built: `server/internal/service`: `POST /guest/orders/{id}/remind`, and the quiet end as the job `service.end_quiet`, every 30 seconds. Point 14 as the contract proposes it)* | D | 8 | Bethe | — | Tests cover all three taps and the three endings. |
| GOO-67 | **Partner API on Goom Verify staging** *(in the Goom Verify repositories)* | H | 8 | Abreham | GOO-108, GOO-128, GOO-155, GOO-15, GOO-56 (the admin console page) | The Goom Cafe test server checks a real receipt against Goom Verify staging. *(GOO-161 found that Goom Verify staging holds fake data only and runs abroad, where telebirr does not answer: the real receipt is checked on production, with a test cafe. For Goom Verify's owner to confirm.)* |
| GOO-70 | Print helper for kitchen and bar (only if printers are chosen) | H | 8 | Abreham | GOO-81 (the kitchen decision) | A confirmed order prints on the right printer. |
| GOO-96 | **Write the phase 3 API contract** *(written: `contract/openapi.yaml` 0.5.0, 17 endpoints for B4, with points 19 and 20 as suggested. Approved by Abreham on 2026-12-12, as contract 0.17.1)* | I | 9 | Bethe | — | Approved by all four; mocks regenerated. |
| GOO-97 | Fix what the load and real-phone tests find (server) | I | 9 | Bethe | — | No open server bugs from those tests. |
| GOO-99 | **Load test of open lines** *(built: `server/internal/app/load_test.go`, in every CI run: 300 lines through the real server, 100 events from four writers; every line gets every event in order, 99% within a second. On a developer's machine: 99% within 43 ms)* | I | 9 | Abreham | — | 300 open connections without slowing down. |

### Exit

- [ ] A guest orders from the sticker; the waiter's **locked** phone buzzes; the waiter confirms;
      the guest's page and the manager's page update at once.
- [ ] A sold-out item is refused and the guest chooses another.
- [ ] A guest's third call buzzes all waiters of the branch and shows red for the manager.
- [ ] A phone that loses signal for 30 seconds catches up with nothing lost.
- [ ] 300 open lines on the test server without slowing down.
- [ ] The buzz relay is ready on the test server (end of Sprint 7).
- [ ] The partner API is on Goom Verify staging (end of Sprint 8).
- [x] The phase 3 contract is approved (by Abreham, 2026-12-12).

### Watch for

- **The order of events** (rule 4) is the easiest thing to get wrong and the hardest to see. Its
  test is written before the hub.
- **A browser's own open line cannot send a login header.** The way the pages log in
  (point 3) must already allow for `/events`.
- **If printers are chosen for the kitchen and the bar,** the print helper is one more kind of
  screen on the open line, and needs its own login (point 17).
- **Two questions must be answered in the phase 3 contract,** before B4 starts: whether rounding
  and the tip apply to cash (point 19), and how the answers of a check are sent
  (point 20).

---

## 7. Phase B4 · Money

**Goal:** tables are paid and closed, with the bank's answer as the evidence.

**Product phase 3 · Sprints 10–12.** Bethe builds the payment rules. Abreham builds the Goom
Verify side: the check, the stored keys, bank accounts, the purge and the integration tests.

**It needs:** the partner API on Goom Verify staging (the gate at the end of Sprint 8). Until
then, and as the fallback, the fake.

### What is built

| Class | Package | Detail |
|---|---|---|
| H | `goomverify` | The client for `POST /partner/v1/check`, `PUT /partner/v1/accounts` and `GET /partner/v1/banks`. Every call carries the hidden key and a time limit. |
| A | `platform/secretbox` | Encrypts the hidden key and the buzz key in the `cafe` row. The key that encrypts them is a setting, held as a secret. |
| J | `goomcafe keys` | Stores the two keys, typed on the server at installation. |
| A | `platform/money` | Cents, the VAT part of a price, and the rounding and tip rule, each as a small tested function. |
| E | `payments` | The three ways to settle; used receipts; tip and rounding; split; closing at 0; moving a payment; closing a table that left without paying. |
| E | `receipts` | The scanned printed receipt, whose total wins. |
| E | `discounts` | By a manager or the owner only, with a reason. |
| E | `paygroups` | Pay together: tables merged for paying. |
| E | `bankaccounts` | The cafe's and each branch's accounts, sent to Goom Verify; the bank status. |
| I | The phase 4 contract | Everything B5 builds for stock and ratings. |
| I | Integration tests | Against Goom Verify staging, with the scenarios Bisrat Beriso wrote. |

### What is due

The amount due is **worked out, never stored**:

```
due of a visit =
      the printed receipt's total, plus items confirmed after it     (when a receipt was scanned)
   or the confirmed, not cancelled items, minus discounts            (otherwise)
   minus the sales part of its payments

due of a pay group = the sum of the due of each of its visits
```

For one payment of `paid` against a due of `due`:

| Case | Sales part | Rounding | Tip |
|---|---|---|---|
| `paid` is `due` or less | `paid` | 0 | 0 |
| `paid` is more, by **10 ETB or less** | `due` | the extra, the cafe's sale | 0 |
| `paid` is more, by **more than 10 ETB** | `due` | 0 | **the whole extra**, to the waiter who took the payment |

So 870 on 860 is 10 of rounding, and 900 on 860 is a tip of 40. Exactly 10 ETB over is rounding.

The VAT part of a price is `price × rate ÷ (1 + rate)`. It is shown on bills and reports, and
never added to what is due.

### One bank-checked payment

1. The waiter picks the bank, then scans, photographs or types the receipt. The app sends it to
   the core with the table.
2. The core calls Goom Verify's check for **the table's branch**.
3. **When the answer is `verified`**, in one transaction, with the visit locked:
   - the bank and the reference go into `used_receipts`. If they are already there, the answer
     is "already used", with when and at which table;
   - the payment is saved with the bank's amount, **credited to the waiter who took it**;
   - the sales part, the rounding and the tip are worked out as above;
   - at 0 due, the visit is settled and closed;
   - the events are written.
4. **Every other answer changes nothing**, and is told to the waiter in plain words:

   | Answer | What the waiter sees |
   |---|---|
   | `not_found` | The bank does not know this receipt |
   | `wrong_account` | The money reached another account. When it is the branch's other account, the app offers "Use Bank to bank" and sends the same check again |
   | `old_receipt` | The receipt is too old, with when it was paid |
   | `bank_slow` | "Try again" |
   | `bank_down` | The bank is down: take cash, or mark "paid, not checked" |
   | `invalid` | Not a receipt of this bank, with a plain message |
   | Checks are switched off | Payment checks are off: take cash, or mark "paid, not checked" |
   | The cafe's hourly limit at Goom Verify is reached | "Try again" in a moment. It is logged, so that we see it |
   | Goom Verify cannot be reached | "Try again" |

   The last three are not in the technical design's list of answers. What Goom Verify sends
   for a key that is off or over its limit must be fixed before its version 1 is frozen
   (point 11).

### Data

| Table | Rules the database enforces |
|---|---|
| `payments` | The kind is `bank_checked`, `cash` or `not_checked`. It belongs to a visit **or** a pay group, never both. Amount, sales part, rounding and tip in cents; the amount is always the sum of the other three. The bank, the account it reached, the reference, when it was paid. The payer's name, removed after 30 days. **Who took it.** A payment row is never changed or deleted. |
| `used_receipts` | The bank and the reference together are unique: a receipt pays once. |
| `printed_receipts` | The number is unique per branch. The total read, the total used, whether it was edited, the order total at that moment, and **the difference**. Who scanned it. |
| `discounts` | For a visit or for one item. An amount or a percent. Who gave it, and a reason that may not be empty. |
| `pay_groups` | The visits in it; who merged them and when; when it was undone. A visit is in at most one open group. |
| `bank_accounts` | Cafe-wide, or one branch. The bank; the number or the phone. Whether Goom Verify has received it. |
| `cafe` (two more columns) | The hidden key and the buzz key, encrypted. *(Built as a table of their own, `cafe_keys`, so that no query of the cafe carries them.)* |
| Each try of a check | Who, when, which visit, which bank, the result, and the time of the first try. No payer name. |

### API

| Group | Endpoints | Level |
|---|---|---|
| Paying a visit | Check a receipt; declare cash; mark "paid, not checked", naming the bank | staff |
| Printed receipt | Save the scanned number and total | staff |
| Pay together | Merge tables; undo; the same three ways to pay, against the group | staff |
| Banks | Which banks work and which are down, for the tiles | staff |
| My day | My sales and my tips | staff |
| Discounts | Give a discount on a visit or an item, with a reason. On a waiter's screen, a manager approves it with his own code and PIN | manager |
| Corrections | Move a payment to another table; close a table that left without paying, with a reason | manager |
| Bank accounts | Read and replace the cafe's and a branch's accounts | owner |
| Guest | The bill, the accounts to pay into, the combined bill, "Paid" | guest |

### Rules that must hold

- **A receipt pays once.** The same bank and reference on another table says "already used".
- **The amount of a bank-checked payment comes from the bank's answer.** The waiter never types it.
- **The payment and its tip go to the waiter who took it.**
- **Cash and "not checked"** are allowed for any waiter, saved with his name, and never counted
  or shown as bank-checked.
- **Split:** payments follow one another on the same visit (860 → 560 → 260 → 0). Cash can be
  mixed in. The visit closes at 0.
- **Paid less** leaves the visit open, showing what is left.
- **The waiter who settles a visit** is the one who takes the payment that brings it to 0. The
  stars go to him (B5).
- **The printed receipt** is optional. A number already used in that branch is refused. From
  then on its total is what is due, and items confirmed afterwards are added on top.
- **A discount by a waiter is refused.** By a manager or the owner it is saved with its reason
  and written to the audit log.
- **Moving a payment:** a manager or the owner only, and logged. The payment is not edited. One
  new row takes it off the wrong visit and another puts it on the right one, each pointing at
  the original. Both visits are then worked out again: the one that lost the payment opens again
  if it now owes, and the one that received it closes at 0.
- **A table that left without paying** is closed by a manager or the owner, with a reason. It is
  kept as "closed unpaid" with what it owed, and is never counted as paid.
- **Pay together:**
  - any waiter may merge open tables of the same branch, and it is saved with his name;
  - a visit that is already in an open group, or already paid, cannot be added;
  - rounding and tip are worked out on the combined total;
  - at 0, **every visit of the group is settled and closed in one transaction**, and each guest
    page is told;
  - the merge can be undone only before the first payment;
  - orders, confirmations and stock stay per table.
- **The first try of a check has a time,** kept by the core. A repeat of the same check (after
  "try again", or with Bank to bank) sends that first time as `scanned_at`, so that Goom
  Verify's 2-hour rule counts from the scan. Goom Verify accepts it only within 30 minutes.
- **A waiter's checks are limited**, so that one phone cannot use up the cafe's hourly limit at
  Goom Verify.
- **Bank accounts:** only the owner changes them. Each change is logged and sent to Goom Verify.
  If Goom Verify cannot be reached, the change is kept and sent again until it arrives, and the
  owner sees that it is not active yet.
- **The keys:** stored encrypted; never in a log, an API answer or an event; never sent to a phone.
- **Payer names** are removed after 30 days by the daily job. Amounts, times and banks stay.

### New settings

| Setting | For |
|---|---|
| `GOOMCAFE_GOOMVERIFY_URL` | Goom Verify's partner address |
| `GOOMCAFE_SECRET_KEY` | Encrypts the two stored keys. A secret |

`GOOMCAFE_BUZZ_KEY` goes away: the buzz key is now stored encrypted.

### New error codes

`receipt_number_already_used`, `visit_already_settled`, `visit_in_pay_group`,
`pay_group_already_paid`, and `approval_invalid` (a manager's code and PIN on a waiter's
screen that do not approve a discount). The phase 3 contract sends a missing reason as
`validation_failed`, like any missing field, instead of `reason_required`.

The answers of a check, "already used" included, are **results, not errors**
(point 20).

### Tests that prove it

Each example of the build plan is a test with its numbers in its name.

- 860 with one telebirr receipt: the table closes.
- The same receipt on another table: "already used".
- Two receipts and cash close a table at 0.
- 870 on 860 is rounding. 900 on 860 is a tip of 40. Exactly 10 ETB over is rounding.
- A printed receipt of 760 on an order of 860 changes what is due and records −100.
- A discount by a waiter is refused; by a manager it is logged with its reason.
- Tables 7 (860) and 8 (540) together: 1,000 telebirr and 400 cash close both, and the merge is
  logged with the waiter's name.
- **Two phones send the same receipt at the same moment: exactly one payment exists.**
- **For any sequence of payments:** a settled visit owes 0, and every payment's amount is its
  sales part, its rounding and its tip.
- A payment moved to another table: the first table opens again, the second closes, and no row
  was edited.
- Every answer of the check, against the fake; each one seen once against staging.
- A name older than 30 days is gone; the payment's amount, time and bank are still there.
- Neither key appears in the log, in an answer or in the database in plain text.

### Tasks

Abreham owns every task below. **Bold** marks a task on the sprint plan's critical path.

| Issue | Task | Class | Sprint | Does | Needs | Done when |
|---|---|---|---|---|---|---|
| GOO-114 | **Used receipts, tip, rounding, split and closing** *(built: `platform/money`, package `payments` and migration 00015, the tables `payments`, `used_receipts` and `check_tries`; `GET /visits/{visit_id}/bill` and `POST /visits/{visit_id}/checks`, every answer a result; settling through `service.Settle`. One package holds payments, and will hold the printed receipt, discounts and pay groups, because the bill is worked out from all of them and features do not import each other)* | E | 10 | Bethe | — | 870 on 860 is rounding; 900 on 860 is a 40 tip; the same receipt twice says “Already used”. |
| GOO-112 | **Payment check through Goom Verify** *(the client built: `server/internal/goomverify`, the check, the accounts and the banks, with the partner key read at each call and a time limit; every answer and refusal tested against a stand-in and against the fake, which CI starts beside the server's tests. The check endpoint comes with GOO-114; staging waits for GOO-67)* | H | 10 | Abreham | GOO-67, GOO-96 | Each answer is covered by a test against the fake and seen once against staging. |
| GOO-117 | Encrypt the hidden key and the buzz key on the server *(built: `platform/secretbox`, AES-256-GCM with a key made from `GOOMCAFE_SECRET_KEY`; package `keys` and migration 00013, the table `cafe_keys`; `goomcafe keys set goomverify\|buzz` and `goomcafe keys status`; the relay client reads the stored key at each buzz)* | A | 10 | Abreham | — | Neither key appears in logs, API answers or the database in plain text. |
| GOO-120 | Fix what the first real checks show in the partner API *(in the Goom Verify repositories)* | H | 10 | Abreham | — | No open partner API bugs from the first staging checks. |
| GOO-144 | Cash and paid-not-checked *(built: `POST /visits/{visit_id}/payments`, split like a bank check, the same `client_id` again answering the first payment; and `GET /me/day`, the caller's payments in the branch's open or last shift, by way, with the rounding counted as sales)* | E | 11 | Bethe | — | Both close a table and are clearly marked in its history. |
| GOO-145 | Printed receipt *(built: migration 00016, the table `printed_receipts`, the number unique per branch; `PUT /visits/{visit_id}/printed-receipt`, saved again to replace it, each save audited as `printed_receipt.saved`; the bill is then its total plus the items confirmed after it. A visit paid in part that a new total leaves owing nothing is settled by the one who saved it: a suggestion, in the contract as "Open (new)")* | E | 11 | Bethe | — | 760 printed on an 860 order changes what is due and records −100. |
| GOO-146 | Discounts and moving a payment *(built: migration 00017. `POST /visits/{visit_id}/discounts`: a manager's or the owner's, or a waiter's approved there with a manager's code and PIN, checked by package auth and limited with the logins of that code. `POST /payments/{payment_id}/move`: two rows that point at the payment, the new visit settled at 0, a settled visit that now owes reopened at the bill stage. `POST /visits/{visit_id}/close-unpaid`. Audited as `discount.given`, `payment.moved` and `visit.closed_unpaid`. A move that would reopen a visit beside its table's newer one is refused: a suggestion, in the contract as "Open (new)")* | E | 11 | Bethe | — | A waiter’s discount is refused; a manager’s is logged with its reason. |
| GOO-147 | **Payment integration tests against Goom Verify staging** *(against the fake: `payments/fake_test.go`, the server's checks sent by the real client to the fake, which CI starts. Every answer, the refusals, and two phones sending one receipt at once. The helper `goomverify/faketest` lets one test at a time hold the fake, because test packages run side by side. Staging waits for GOO-67: the same tests, pointed at it)* | I | 11 | Abreham | GOO-130 (the fake's scenarios), GOO-67 | The tests run against staging and pass. |
| GOO-5 | Pay together *(built: migration 00018, the tables `pay_groups` and `pay_group_visits`, a payment or a check's try being a visit's or a group's. `POST /pay-groups`, `GET /pay-groups/{id}`, `/undo` before the first payment, and the group's `/checks` and `/payments`, which share the visit's code (package payments, `payee.go`). At 0 every table of the group is settled at once; a visit in an open group is paid only through it, closes unpaid with it, and does not take or give a moved payment. `GET /guest/bill`: the visit's bill or its group's, and the accounts at banks that are not down. Audited as `pay_group.made` and `pay_group.undone`)* | E | 12 | Bethe | — | Tables 7 (860) and 8 (540): 1,000 telebirr + 400 cash closes both, and the merge is logged with the waiter’s name. |
| GOO-13 | Write the phase 4 API contract *(written: contract 0.6.0, section "Stock and ratings (phase 4)". Ingredients, recipes of items, sizes and options, stock entries, the movements in pages, the stock warnings, the event `stock.low`, the guest's stars and thumbs, a branch's ratings, and the stars in `GET /me/day`. Points 21 to 23 as suggested; one new code beside the plan's two, `ingredient_in_use`. Open (new): cancelling part of an item's quantity, which the plan's "cancelling one puts half back" needs. The 14 new endpoints are in `notBuiltYet`; approved by Abreham on 2026-12-12, as contract 0.17.1, with the partial cancel decided as suggested and built in contract 0.18.0)* | I | 12 | Bethe | — | Approved by all four; mocks regenerated. |
| GOO-7 | Bank accounts and bank status *(built: `server/internal/banks`, migration 00014; `GET /branches/{branch_id}/banks`, `GET`/`PUT /bank-accounts`; the jobs `banks.refresh` and `banks.send_accounts`, every minute; the setting `GOOMCAFE_GOOMVERIFY_URL`)* | E | 12 | Abreham | — | A change reaches Goom Verify; a bank that is down shows as down. |
| GOO-10 | The 30-day payer-name purge *(built: the daily job `payments.forget_names`, which empties `payer_name` on payments taken more than 30 days ago, and reads them through the partial index `payments_named` of migration 00019; the trigger already allows only that change)* | E | 12 | Abreham | — | A test proves names older than 30 days are gone. |
| GOO-17 | Prepare the partner API’s Goom Verify production release *(in the Goom Verify repositories)* | H | 12 | Abreham | — | A release checklist is written and reviewed. |
| GOO-161 | Payment checks as Goom Verify really checks them *(built, after reading Goom Verify's backend: partner contract draft 2, the fake, the client, migration 00020. The bank tile is the bank paid from, and "Bank to bank" names the bank it went into, `into_bank`; a receipt is used by its bank and number, and a CBE Birr payment into CBE under its twin too; `invalid` carries a reason the waiter can act on; `bank_off`; Goom Verify's six banks, no Awash; one account per bank per branch. Our contract 0.6.1)* | H | 12 | Bethe | — | The partner contract, the fake, the client and the checks agree, and CI passes. |
| GOO-162 | Refusals as one flat body, and 401 is always signed_out *(built: the waiter app's contract draft answers `{"code", "message"}` and ends the session on any 401; Bethe decided the server answers the app's draft exactly, and the flat body for every endpoint. A wrong password, PIN or join code, and a login from a removed phone, are 400s with their own codes. The 429 code is `too_many`, which the app words as "too many tries". Contract 0.7.0)* | I | 12 | Bethe | — | The server and the contract agree, and CI passes. |
| GOO-163 | The waiter app's sign-in: staff code and PIN, no join code *(built: Bisrat Beriso decided on 10 Dec that a waiter signs in as in the Goom Verify app, which replaces GOO-88's join codes. `POST /sessions` with the phone's own `device_id`, `DELETE /sessions/current`, `PUT /me/pin` (weak PINs refused; this phone stays signed in, the others are signed out), `PUT /me/shift`, and `PUT /me/buzz` answering 204. The staff pages' login is the managers' only. Migration 00021. Contract 0.8.0)* | B | 12 | Bethe | — | The app's sign-in screens work against the server unchanged, and CI passes. |
| GOO-164 | The waiter app's open line: its event kinds, and no buzz off shift *(built: a waiter's `GET /events` is in the waiter app's words, `WaiterEvent`: `new_order`, `extra_order`, `called`, `bill_please`, `all_waiters` or `changed`, which the feature recording the event chooses, with the table's name (`T7`, a proposal: the server knows only numbers) and `mine`. 409 `too_old` instead of `reload`; a `: ping` every 15 seconds. The managers' and owner's lines are unchanged. The buzz worker skips waiters off shift. Migration 00022. Contract 0.9.0)* | D | 12 | Bethe | — | The app's live updates and buzzes work against the server unchanged, and CI passes. |
| GOO-165 | The waiter app's tables: my tables, the others, a table now, the alerts *(built: the new feature `waiterapp` only reads, and answers in the waiter app's words: `GET /my-tables`, `GET /tables?query=`, `GET /tables/{id}`, `GET /alerts`, and `GET /stock-warnings`, which is empty until GOO-47. A table's need is `bill_please`, then `new_order` or `extra_order`, then `called`. What it owes comes from paying's own bill rules, through `waiterapp.Money`, which `app` adapts from `payments.Owed`. `service` answers `POST`/`DELETE /my-tables/{id}` (`assigned_table`) and `POST /alerts/{id}/handled`. Proposals: a line's options follow its name in brackets; a refused or cancelled line is `sold_out`; a payment moved away is left out. Contract 0.10.0)* | D | 12 | Bethe | — | The app's Tables and Table screens work against the server unchanged, and CI passes. |
| GOO-166 | The waiter app's orders and menu: confirm, change a line, by mouth, sold out *(built: `service` answers the app's `POST /tables/{id}/orders/{orderId}/confirm`, `PUT /tables/{id}/orders/{orderId}/lines/{lineId}`, `POST /tables/{id}/by-mouth` and `PUT /menu/items/{id}/sold-out` (any waiter); `waiterapp` answers `GET /menu`. Confirming and by mouth take the `Idempotency-Key` (`platform/idem`). A line that waits takes 1 to 99 and 0 takes it off; a confirmed line only goes down, `already_paid` when the bill would fall below what is paid, which paying says through `service.Bills`. Migration 00023: up to 99 of a line, its quantity changes, the order keeps its key's ID (a key takes up to 1024 characters, since the app's own keys pass the draft's 80). Proposal: a line taken off is refused as "other" and hidden. A bill paid in part that a smaller line brings to 0 is settled, through paying's `BillChanged`, as after a discount. Contract 0.11.0)* | D | 12 | Bethe | — | The app's order and menu screens work against the server unchanged, and CI passes. |
| GOO-167 | The waiter app's paying: check, cash, not checked, printed bill, pay together *(built: `payments` answers the app's `POST /tables/{id}/payments/check`, `/cash` and `/not-checked`, `PUT` and `DELETE /tables/{id}/printed-receipt`, and `POST` and `DELETE /tables/{id}/pay-together`; `banks` answers `GET /banks`; `waiterapp` answers `GET /tables/{id}/pay-with`. A table pays its open visit, or its group's whole bill, by the same rules as the visit and group paths; the Idempotency-Key makes each payment's `client_id`. A check of a table that owes nothing is refused before Goom Verify is asked. Migration 00024: a printed bill's number may be empty, and it keeps `edited`. Proposal: a printed bill's number stays used for good in the branch, where the app's draft frees it when the table closes. Contract 0.12.0)* | E | 12 | Bethe | GOO-166 | The app's Pay screens work against the server unchanged, and CI passes. |
| GOO-168 | The waiter app's My day: my numbers and my payments, by the cafe's day *(built: `payments` answers the app's `GET /me/day` and `GET /me/payments`, for today or yesterday, midnight to midnight in Addis Ababa (`clock.Day`). Sales are the confirmed items of the orders the waiter confirmed; tables settled are the visits their payments settled (migration 00025, `table_visits.closed_by`); a moved payment counts once, where it went. Stars wait for ratings (GOO-55). `GET /cafe` already matched. Contract 0.13.0)* | E | 12 | Bethe | GOO-167 | The app's My day and "See all" work against the server unchanged, and CI passes. |
| GOO-169 | The waiter app's moving guests: everything of theirs goes to a free table *(built: `service` answers the app's `POST /tables/{id}/move`; `waiterapp` answers `GET /tables/{id}/move-to`. The visit with its orders, payments and printed bill, the orders that wait, and the open calls, "bill please" and alert move to a free table; the guests' phones follow with the new sticker code; the requests reach the new table's waiter; a table not the mover's own joins their tables. Refused: `not_free`, `same_table`, `paying_together`. Audited (`table.guests_moved`), event `visit.moved`. Decided by Bisrat Beriso, 10 Dec. Contract 0.14.0)* | D | 12 | Bethe | GOO-166 | The app's Move screen works against the server unchanged, and CI passes. |
| GOO-170 | The waiter app's updates: GET /app/latest, and the APK at /app/ *(built: package `releases` answers the app's `GET /app/latest` (public) from the data folder's `app/latest.json`, which the app's `tool/build_cafe.ps1` writes, and serves the APK at `/app/<file>`. Nothing to give, or a `latest.json` that names no APK of the folder at the server's own address, answers 204 (and is logged). `goomcafe-app` puts the files there, on the cafe's server (deploy/cafe; until 2026-12-13 the plan said goomcafe-update, which never did). Contract 0.15.0)* | J | 12 | Bethe | — | The app offers an update put in the folder and downloads it from the server, and CI passes. |

### Exit

- [ ] A table pays 860 with one telebirr receipt checked through Goom Verify staging and closes.
- [ ] Every test above passes, the two-phones test included.
- [ ] A bank marked down in Goom Verify shows as down within a minute.
- [ ] An account changed by the owner reaches Goom Verify.
- [x] The phase 4 contract is approved (by Abreham, 2026-12-12).

### Watch for

- **This phase holds the rules that cost money when wrong.** Every rule above is a test before
  it is code.
- **The night report of B5 must balance.** It can only balance if every payment keeps its sales
  part, its rounding and its tip apart from the first day.
- **Three questions must be answered in the phase 4 contract,** before B5 starts: one star
  rating per visit or per phone (point 21), how a recipe, a size and an option combine
  (point 22), and the "refused-back" kind of stock movement (point 23).

---

## 8. Phase B5 · Stock, ratings and reports

**Goal:** stock follows every confirmed order, guests rate their visit, and the owner sees every
branch with a night report that balances.

**Product phases 4 and 5 · Sprints 13–16.** Bethe builds stock and the owner's numbers. Bisrat
Beriso builds the server side of ratings. Abreham builds the report queries, the night report,
the cash check and the Ethiopian calendar.

### What is built

| Class | Package | Detail |
|---|---|---|
| F | `stock` | Ingredients and units per branch; recipes for items, sizes and options; movements; deliveries, real counts, waste; warnings. |
| F | `ratings` | Stars for the visit, a thumb for each dish. |
| G | `reports` | The report queries; the owner's "Today"; the night report; the shift cash check; the line of manager changes. |
| G | `audit` (reading) | The audit log API, with filters. |
| A | `platform/ethcal` | The Ethiopian calendar, ported from Goom Verify's logic. |
| I | The phase 5 contract | The owner's numbers, the night report, the cash check, the audit log API. |

### How stock plugs in

`orders` has called "take stock" since B3, inside the transaction of a confirmation. Until now
it did nothing. In this phase `stock` answers that call:

- **confirming** an item writes one movement per ingredient of its recipe, its size and its options;
- **cancelling** an item writes the opposite movements;
- nothing in `orders` changes.

### Data

| Table | Rules the database enforces |
|---|---|
| `ingredients` | Per branch. A unit: `g`, `ml`, `piece` or `bottle`. A warning level. |
| `recipe_lines` | What an item, a size or an option uses: an ingredient and a whole number of its unit. |
| `stock_movements` | The kind: `sold`, `cancelled`, `delivered`, `counted`, `waste` (point 23). A signed whole number of the unit. Who and when. Never changed or deleted. The stock of an ingredient is the sum of its movements. |
| `ratings` | Stars from 1 to 5 for a visit, credited to the waiter who settled it. |
| `dish_ratings` | A thumb up or down for one order item. |
| `branches` (one more column) | The closing time, set by the manager, which ends the branch's day. |
| The stored night reports | One per branch per day, kept as it was produced. |

### API

| Group | Endpoints | Level |
|---|---|---|
| Ingredients and recipes | Create and change ingredients; set the recipe of an item, a size, an option | manager |
| Stock | Enter a delivery, a real count, waste; the stock list with its warnings | manager |
| Ratings | Give the stars; give a thumb for one of my dishes | guest, after settling |
| My day | My stars, beside my sales and tips; the stock warnings a waiter needs | staff |
| Branch numbers | Today; the night report of a day; the shift cash check | manager |
| Owner numbers | Today for every branch and the total; staff numbers; receipt differences; "3 price changes today" | owner |
| Audit log | Read, filtered by branch, person, day and kind | owner |

### Rules that must hold

**Stock**

- **Stock never blocks a sale.** It only warns. A stock below zero is allowed and shown.
- **Every confirmed order takes its ingredients off that branch's stock**, in the transaction of
  the confirmation.
- **A cancelled item puts its ingredients back.**
- **A real count** writes the difference as a movement: 130 counted against 136 expected is
  "6 missing".
- **A recipe that changes does not rewrite the past.** Movements keep the amounts they had.
- **Amounts are whole numbers of the unit.** An ingredient that is used in parts is entered in a
  smaller unit: onion in grams, not in pieces.

**Ratings**

- **Only after the visit is settled**, in any of the three ways. A table closed unpaid is not
  rated.
- **The stars go to the waiter who settled the visit.** For tables that paid together, to the
  waiter who settled the group.
- **A thumb is for a dish of the guest's own order.**
- Everything is optional.

**Reports**

- **The night report balances:** the money taken (bank-checked + cash + not checked), less the
  tips, is the day's sales. Sales are the sales parts and the rounding of the day's payments.
- **Every settled visit's sales parts add up to what it owed** (guarantee 1), so the day's sales
  are what its settled tables owed, plus the part-payments of tables still open.
- It shows, per branch: money by bank and wallet; cash; not checked; tips; discounts; printed
  receipt differences; tables still open, with what they owe; how often guests had to call
  again, per waiter. It also lists the tables closed unpaid, with what they owed: the build
  plan's list does not name them, and without them the day cannot be explained.
- **It is produced at the branch's closing time** and stored. The same day can be produced
  again from the data, and gives the same numbers.
- **The shift cash check** compares the cash a waiter declares with the cash payments he took.
- **The owner's numbers come from the one database**, live, for every branch and the total.
- **Reports are answered as data.** The page makes the PDF and the CSV. An Excel file, if it is
  needed, is the one export the server would make.
- **Dates** follow the cafe's calendar setting. Ethiopian dates match Goom Verify's for the same
  day. A branch's day is counted in Addis time.

### New error codes

`visit_not_settled`, `already_rated`.

### Tests that prove it

- Tibs = 250 g beef + 1 onion + 2 injera can be entered and used.
- Confirming 2 tibs takes 500 g beef and 4 injera off that branch's stock. Cancelling one puts
  half back.
- A count of 130 injera against 136 shows "6 missing".
- An order is confirmed while its ingredient is at zero: it is confirmed, and a warning shows.
- A guest rates after paying; the stars reach the waiter who settled; each thumb reaches its dish.
- A rating before settling is refused.
- **A test day's night report balances**, with a split bill, a tip, a rounding, a discount, a
  printed receipt that differs, a table that paid together, a table closed unpaid and a table
  still open in it.
- The owner sees two branches and the total.
- Every report query runs on a year of generated data inside its time budget.
- The Ethiopian calendar gives Goom Verify's result for the same dates.

### Tasks

Abreham owns every task below. **Bold** marks a task on the sprint plan's critical path.

| Issue | Task | Class | Sprint | Does | Needs | Done when |
|---|---|---|---|---|---|---|
| GOO-47 | Ingredients and recipes *(built: package `stock` and migration 00028, the tables `ingredients` and `recipe_lines`. `GET`/`POST /branches/{branch_id}/ingredients`, `PATCH /ingredients/{ingredient_id}`, `GET`/`PUT /menu-items/{item_id}/recipe`, `PUT /item-sizes/{size_id}/recipe` and `/item-options/{option_id}/recipe`. Point 22 as the contract proposes: a size's lines replace the item's, an option's are added and may give back. `stock.Uses` says what one item sold uses, for GOO-48 to take off on confirm. A recipe is set on a branch's own menu with that branch's ingredients, which the database holds; an ingredient a recipe uses stays switched on. Every stock is 0 until GOO-48 adds the movements)* | F | 13 | Bethe | GOO-13 | Tibs = 250 g beef + 1 onion + 2 injera can be entered and used. |
| GOO-48 | Stock movements on confirm and cancel *(built: migration 00029, the table `stock_movements`, never changed or removed, and the ingredient's stock, which a trigger keeps as the sum of its movements. Live service asks `stock` through `service.Stock`: confirming lines, a guest's order or one by mouth, sells what they use by the recipe then, times their quantity; a manager's cancel, or the waiter app taking some or all of a confirmed line off, puts back that share of what the line took, whatever the recipe says by then. Movements lock their ingredients in the order of their IDs, so sales at once never deadlock. `GET /ingredients/{ingredient_id}/movements`, in pages. The entries, `stock.low` and the warnings are GOO-53's)* | F | 13 | Bethe | — | Confirming 2 tibs takes 500 g beef and 4 injera; cancelling one puts half back. |
| GOO-49 | Report queries *(built: package `reports`, read only, with no routes until the phase 5 contract (GOO-57): the money by branch, way and bank, which balances; what each person did, by My day's rules, with the cash they took; the discounts; the printed receipts that differ; the tables closed unpaid; the tables open at a moment. Each reads some branches over a time, so where a day ends (point 24) stays the caller's. What a table owes stays paying's, asked by the night report (GOO-62). Stars, dish ratings and stock join when their tables exist (GOO-55, GOO-47, GOO-48). Package `yeardata` makes the year of two busy branches, 219,000 visits, in about a minute; the rush-hour test of B6 uses it again. Migration 00026 adds the indexes: each query answers a day in under 20 ms, inside a budget of 100 ms; the slowest took 170 ms without them)* | G | 13 | Abreham | — | Each query runs fast on a year of generated data. |
| GOO-55 | Ratings (server side) *(built: package `ratings` and migration 00027, the tables `ratings` and `dish_ratings`, never changed or removed. `GET /guest/rating`, `POST /guest/rating/stars` and `/dishes`, once the visit is settled, and `GET /branches/{branch_id}/ratings`. Stars once per phone and visit (point 21, as the contract proposes), credited to the person who settled the visit (`closed_by`), for a group the one who settled it; a thumb once per phone and line, for a confirmed line of an order the phone sent. "Once" is the database's: two taps at the same moment give one rating. The waiter app's My day now has the day's stars. The reports add stars and dish ratings with the night report and the owner's numbers (GOO-62, GOO-94))* | F | 13 | Bisrat Beriso | — | Stars reach the right waiter; dish ratings show per dish. |
| GOO-53 | Deliveries, counts, waste and warnings *(built: migration 00030, the table `stock_entries`, never changed or removed, each line a movement of its entry. `POST /branches/{branch_id}/stock-entries`: a delivery adds, waste takes off and says why, a count writes the difference from the stock then (130 against 136 is -6). `GET /branches/{branch_id}/stock-warnings`, for any staff: the switched-on ingredients at their level or below, each with the items switched on whose recipe takes some. `stock.low` to the managers and the owner when a movement, a sale or an entry, brings one there, once a branch per transaction. Every transaction locks its ingredients before it records an event, so live service now asks the stock before recording its own. The waiter app's own `GET /stock-warnings` and each line's stock level stay empty and "ok", as its contract says, until GOO-93 or a contract change)* | F | 14 | Bethe | — | A count of 130 injera against 136 shows “6 missing”. |
| GOO-57 | Write the phase 5 API contract *(written: contract 0.16.0. Each branch has a closing time, `PUT /branches/{branch_id}/closing-time`, that ends its day (point 24, as suggested: a payment counts on the day it was taken, a table open at the closing time is listed as open; a time before 12:00 is the next morning). The night report of a day, kept as made at the closing time, `GET /branches/{branch_id}/night-reports` and `/{date}`; the day so far, the same report, `GET /branches/{branch_id}/today`. The shift cash check, `GET /shifts/{shift_id}/cash`, and the cash a waiter hands in, `PUT /shifts/{shift_id}/cash/{staff_id}`. The owner's numbers: `GET /reports/today`, `/reports/staff`, `/reports/receipt-differences`, `/reports/price-changes`. The audit log filtered by branch, person, day and action; the ratings by days. New code `day_not_ended`; new actions `branch.closing_time_set`, `cash.handed_in`. Approved by Abreham on 2026-12-12, as contract 0.17.1 with the waiter app's stock (0.17.0): My day stays midnight to midnight; the manager, not the waiter, enters the cash handed in. All of it is built)* | I | 14 | Abreham | — | Approved by all four; mocks regenerated. |
| GOO-62 | Night report, first version *(built: migration 00031, each branch's closing time and the table `night_reports`, one a branch a day, never changed or removed. `PUT /branches/{branch_id}/closing-time`. A day ends at the closing time, the next morning's before noon, and begins where the day before ended, so a new closing time changes no day that has ended. The job `reports.night` makes each ended day's report a minute after its end, for every branch switched on, the days missed while the server was down included, from the day the branch was made; asking for a report makes the ended days first. `GET /branches/{branch_id}/night-reports` and `/{date}` answer it as it was made; `GET /branches/{branch_id}/today` is the day so far. It has the money by way and bank, which balances, the discounts, the printed receipts that differ, the tables open at its end and closed unpaid with what paying says they owe, and each person's numbers with their stars. Package `platform/ethiopian` gives each day's Ethiopian date; GOO-98 checks it against Goom Verify's. A table that pays with a group counts only its own payments, and what a table owes is read when the report is made: GOO-95's)* | G | 14 | Abreham | — | A test day’s night report shows sales by payment type. |
| GOO-93 | Finish the stock work from phase 4 *(built: the waiter app now shows the real stock. `stock.Levels` says of a serving how many more the stock allows, the fewest any ingredient allows and never below 0, and whether it is `out` (none left), `low` (an ingredient at its warning level or below) or `ok`; it takes what a sale would, point 22, and a test holds it against `stock.Uses` for every size and option. `GET /menu` asks at each item's cheapest size with no option, a table's lines at their own size and options, and the waiter app's `GET /stock-warnings` lists the menu's items that are low or out, the fewest left first. `waiterapp.Stocks`, which `app` adapts from the stock. It only warns: nothing is refused. The other open phase 4 stock issues, GOO-51, GOO-66 and GOO-90, are the apps' and the web's. Contract 0.17.0)* | F | 15 | Bethe | — | No open phase 4 stock issues. |
| GOO-94 | Owner dashboard data: Today and staff *(built: `GET /reports/today`, each branch switched on with its own day so far, the night report in short, and the total, which balances, read in one snapshot; with the prices changed since the first of those days began, counted from the log through migration 00032's index of price changes. `GET /reports/staff` and `/reports/receipt-differences`, for one branch or all, over a range of days: each branch's own days, as their night reports were made, the day in progress when a date is left out. The list of price changes is GOO-134's)* | G | 15 | Bethe | GOO-57 | The owner endpoints return live numbers for two branches. |
| GOO-95 | Night report, full *(built: the setup test's day is the test day, through the API: a bank check with a tip, a split bill (not checked and cash) with a rounding, a discount, a printed receipt that differs, two pay groups, a payment moved, a table closed unpaid and tables still open. Its day so far is 354.50 taken: bank 146 + cash 188.50 + not checked 20, less 40 of tips, is 314.50 of sales, and the sales are what paying says each table owed, the 50 santim of rounding on top; what the open and unpaid tables owe is paying's too. A pay group's payments are shared among its tables, in paying's order, so the tables of a group open or closed unpaid owe, added up, what the group owes (`payments.BillAndGroup`). Not done: what a table owes is as paying says when the report is made, a minute after the day ends, or when the server comes back after being down)* | G | 15 | Abreham | — | Bank + cash + not checked = sales, with tips apart, for a test day. |
| GOO-98 | Ethiopian calendar in Go *(built: package `platform/ethiopian`, made in GOO-62, gives each Gregorian day its Ethiopian date. Checked against Goom Verify's own `ethiopian()` (`backend/app/reports/period_text.py`, its commit 3755fec), run as it is: every day from 1900 to 2200 agrees, and the test keeps 1950 to 2150, every day, from the month starts Goom Verify gives (`testdata/goomverify-month-starts.txt`, with the script that makes it). The names of the months and days stay with the pages, which make the PDF and the CSV)* | A | 15 | Abreham | — | Tests match Goom Verify’s output for the same dates. |
| GOO-134 | Price-change line and audit log API *(built: `GET /reports/price-changes`, the owner's, lists each price of an item, a size or an option changed over the days asked (the day in progress when left out), newest first, with who changed it, the price before and after, and the item and the size or option as they were called then: the log holds every rename, so the name at a moment is the "from" of the first rename after it, or the name now (migration 00034, an index of the renames). A shared menu's change has no branch; asked for a branch, the list holds its own menu's changes and those of the shared menu its menu was copied from. For the whole cafe, from the start of the earliest branch's first day to the end of the latest's last, as Today counts them. Both audit log routes are filtered by person, day (midnight to midnight in Addis) and action or kind of action (`menu_item`), and the whole log by branch too; the filters hold across pages. Not done: a filter for a rare person or an old day walks the log back from its newest entry, which is fine for a cafe's years of log, but would need indexes of its own for much more)* | G | 16 | Bethe | — | The owner endpoints show the day’s manager changes. |
| GOO-135 | Shift cash check *(built: migration 00033, the table `cash_hand_ins`, one row a person a shift. `GET /shifts/{shift_id}/cash` lists, by name, the people with tables in the shift, those who took cash in it and those whose cash was entered: each one's cash payments at the branch while the shift was open (up to now while it is open), the tips included, the cash they handed in and the difference, below 0 when cash is missing. A moved payment changes nothing: its two rows keep its time and taker. `PUT /shifts/{shift_id}/cash/{staff_id}`, by a manager of the branch or the owner, enters it while the shift is open or after it closed; entering it again replaces it, and the log keeps each one as `cash.handed_in`, with the amount before and after, what was expected then, and the note. A shift never opened has no cash: an empty list, and 409 to enter any. In the setup test, Saturday's cash is the day's cash, and Dawit hands in 5 birr short)* | G | 16 | Abreham | — | A waiter’s declared cash is compared with what the system expects. |

### Exit

- [x] The stock examples above hold on the test server: `deploy/test/examples.sh`, run on a test server over HTTPS.
- [x] A guest rates after paying; the stars reach the right waiter; the dish ratings show per dish (`TestSettingUpACafe`, table 3).
- [x] The owner sees two branches and the total, live (`TestSettingUpACafe`, the owner's numbers).
- [x] The night report of a test day balances (`TestSettingUpACafe`, the test day of GOO-95).
- [x] The phase 5 contract is approved (by Abreham, 2026-12-12; contract 0.17.1).

### Watch for

- **Where a day ends.** A table can be open across the closing time (point 24). It must be
  answered in the phase 5 contract, which is written inside this phase.
- **A year of data** is the size the queries are tested on. The generated data is made once, in
  this phase, and used again by the rush-hour test of B6.

---

## 9. Phase B6 · Hardening, release and pilot

**Goal:** the backend can be installed, updated, restored and trusted in a real cafe. Then it
runs one.

**Product phases 6 and 7 · Sprints 17–21.** Bethe does the security pass and the fixes. Abreham
builds the install and update scripts, backups, the package and monitoring, releases the partner
API to Goom Verify production, and installs the pilot server.

### What is built

| Class | Piece | Detail |
|---|---|---|
| I | The security pass | Every route against its declared level (rule 1): the login, the role, the branch, the guest limits, the size limits. The keys are never sent to a phone. Each finding is filed as an issue. |
| I | The rush-hour test, and its fixes | 40 tables, 6 waiters, one order a minute per table, with payments, on the test server. |
| J | `goomcafe-install` | A new server becomes a running cafe: Caddy, the core, the database, backups, every setting, `goomcafe setup`, `goomcafe keys`. |
| J | `goomcafe-update` | Run by us, when invited: back up, install the package, migrate, start, check `/readyz`. If the check fails, put the old version and the backup back. |
| J | Backups | pgBackRest, encrypted, to the second place: a full copy at night and the write-ahead log during the day. **The photo folder is backed up too.** A restore on a clean server is done and written down. |
| J | The signed package | The Go program, the built pages and the matching waiter APK, signed, with the hidden client mark. |
| J | Monitoring | Is the server up; are the backups fresh; can Goom Verify be reached. Each one alerts when it fails. |
| H | The partner API in Goom Verify production | Before the pilot. |
| J | The handover document, server parts | Run, back up, restore, restart, update; what to do when a bank is down; who to call. |
| J | The pilot | Install; enter the menu and the recipes with the manager; fix what the daily list shows; compare each night report with the restaurant's own count. |

### What must be true before a real cafe

| Area | Check |
|---|---|
| Access | Every route has its level, and the test of guarantee 3 covers every route *(done: GOO-9)* |
| Secrets | No key in the log, an answer, an event, the package or a phone |
| The clock | The server's clock is kept right (NTP). The 30-minute and 2-hour rules depend on it *(goomcafe-install switches NTP on, GOO-16; the stand-in, a container, cannot prove it: check it on the pilot server)* |
| Open lines | The server and Caddy accept more open connections than the rush-hour test used *(the rush-hour test held 87 through Caddy, GOO-27; the load test held 300 on the server itself, GOO-99; 300 through Caddy is still to check)* |
| Disk | The log is limited in size; events are deleted after 24 hours; the photo folder has room *(the log: five files of 20 MB per container, GOO-16)* |
| The database | The connection pool is sized for the rush-hour test; slow queries are logged, without their values *(the pool: the default 10 connections held the rush-hour test, GOO-27; the slow queries' log is still to do)* |
| Stopping | Stopping the server closes the open lines first, and loses no committed change |
| Updating | An update that fails leaves the cafe on the old version with its data *(done: GOO-16)* |
| Restoring | Someone who did not write the document restores the database on another server *(the restore is built and tested, GOO-20; the person who did not write it is still to do it, on the pilot's backups)* |

### Rules that must hold

- **Updates happen only when the client asks.** Nothing in the program updates itself.
- **There is no remote off switch.** Only payment checks can be switched off, and that happens
  in Goom Verify.
- **The client keeps the master password.** We get access only when invited.
- **No real customer data on the test server**, and no real payer name in a test or a log.

### Tests that prove it

- A new test server becomes a running cafe with `goomcafe-install`.
- The database is restored from backup on another server, and the restored cafe works, photos
  included.
- An update with a migration; and an update that is made to fail, which leaves the old version
  running.
- The rush-hour test runs without delays *(done: GOO-27)*.
- The security checklist is ticked for every route, with no open finding.
- A test cafe checks a real receipt against Goom Verify production.

### Tasks

Abreham owns every task below. **Bold** marks a task on the sprint plan's critical path.

| Issue | Task | Class | Sprint | Does | Needs | Done when |
|---|---|---|---|---|---|---|
| GOO-9 | **Security pass over every endpoint** *(done: [`docs/SECURITY-PASS.md`](SECURITY-PASS.md), one row for each of the 149 routes, which `TestTheSecurityChecklistNamesEveryRoute` keeps complete. Guarantee 3 is now a test: the setup scenario calls every route that names a thing in its path, with Bole's things and a body that passes, as Piassa's manager, a waiter of Piassa and a guest's phone, and each is refused with nothing written; every read with nothing in its path, by the two of Piassa, names none of Bole's things; and no answer of the scenario holds the partner key or a hash. Two findings, filed under GOO-41: many stars from a photographed sticker (GOO-171), and a manager's cancel that does not ask paying (GOO-172))* | I | 17 | Bethe | — | A checklist per endpoint is ticked; findings are filed as issues. |
| GOO-16 | **goomcafe-install and goomcafe-update** *(done: [`deploy/cafe/`](../deploy/cafe/README.md), for Ubuntu 24.04 LTS (decided by Abreham on 2026-12-12). `package.sh` makes one version's package, with its images, so the server pulls nothing but Docker. `goomcafe-install` installs Docker from Docker's repository, switches on NTP, makes the cafe's secrets in `/opt/goomcafe/cafe.env` (root only), starts PostgreSQL 16, the migrations, the core and Caddy, sets up the cafe and shows the owner's password once, stores the keys, and checks HTTPS; run again after a stop, it keeps its secrets; once finished, it refuses. `goomcafe-update` stops the server, copies the database, starts the new version, and checks its version and HTTPS; if anything fails, it puts back the old version and the database. `deploy/cafe/test/run.sh` proves it on a stand-in for a new server, a container with systemd and its own Docker: installed from the commit before migration 00033, refused a second time, an update whose migration fails leaves it on migration 32 with its branch, and the update to this version runs 00033 and 00034 and keeps it. The database's image is Debian's, so that pgBackRest (GOO-20) joins it without moving the data to another C library)* | J | 17 | Abreham | — | A new test server becomes a running cafe with goomcafe-install. |
| GOO-20 | **Backups and the restore test** *(done: [`deploy/cafe/`](../deploy/cafe/README.md), to our backup server over SSH (decided by Abreham on 2026-12-12). The database's image is PostgreSQL 16.14 with pgBackRest: the write-ahead log goes over SFTP all day (a file closed at least every 15 minutes), and `goomcafe-backup`, on a systemd timer, makes a full backup at 03:30 in Addis Ababa and adds the new photos with rsync. Encrypted with AES-256 by a passphrase shown once at the install, for Goom's password manager; the backup server's host key is checked. Kept 14 days: a payer's name is gone from every backup at most 44 days after it was written. `goomcafe-install --restore` makes a new server the same cafe: the latest full backup, the log after it, the photos; the database's user gets the new server's password, and the keys are stored again. `deploy/cafe/test/run.sh` proves it: two full backups the backup server cannot read, then the server is switched off, and another new server, at another address, is restored with the branch made after the last backup, the owner's password and the photo, and backs up in its turn)* | J | 17 | Abreham | — | The database is restored on another server and works. |
| GOO-27 | **The rush-hour test** *(done: [`deploy/test/rushhour.sh`](../deploy/test/README.md), Bisrat Beriso's lane, done by Abreham. Point 18, decided by Abreham on 2026-12-12: 95% of the answers inside 300 ms, 99% inside 1 second, every event on the staff's lines within 1 second, and no unexpected answer. On the test server with a year of service already in its database (219,000 visits): 40 tables, 6 waiters and a manager, two guest phones per table, 87 open lines. Each table orders once a minute, one order in two from a guest's phone, which the waiter confirms from their open line as the app does, the other by mouth; after ten orders the bill, two visits in five paid by a receipt the fake Goom Verify checks, the rest in cash. By default it runs for 5 minutes at 10 times the speed: 164 visits paid of the 165 the timetable holds, 1,640 orders, 4,150 answers, 95% inside 41 ms, 99% inside 52 ms, the slowest 176 ms; 10,168 events, 99% within 10 ms, the latest 140 ms. Nothing to file for GOO-41)* | C | 17 | Abreham | — | It runs without delays; anything found is filed. |
| GOO-41 | **Fix what the security and rush-hour tests found** *(done, 2026-12-13, contract 0.19.0: the rush-hour test found nothing; the security pass found two. GOO-171: only a phone that sent an order the waiter confirmed gives stars, new code `did_not_order`, decided by Abreham. GOO-172: a manager's cancel asks paying as the waiter app's change of a line does: `visit_already_settled`, `already_paid`, `bill.changed`, and a bill paid in part settled at 0)* | I | 18 | Bethe | GOO-9, GOO-27 (the rush-hour test) | No open findings. |
| GOO-43 | **The signed package** | J | 18 | Abreham | — | One signed package installs with goomcafe-install. |
| GOO-45 | Monitoring basics | J | 18 | Abreham | — | Each check alerts when it fails. |
| GOO-46 | **Partner API to Goom Verify production** *(in the Goom Verify repositories)* | H | 18 | Abreham | GOO-17 | A test cafe checks a real receipt against Goom Verify production. |
| GOO-74 | Menu and recipes with the manager | J | 19 | Bethe | — | The pilot branch’s menu is complete; recipes cover the best sellers. |
| GOO-72 | **Install the pilot server** | J | 19 | Abreham | GOO-16, GOO-43, GOO-46, GOO-38 (the licence contract) | The pilot server runs, backs up, and checks a real receipt. |
| GOO-105 | Pilot fixes: server | J | 20 | Bethe | — | No open server problems older than the sprint. |
| GOO-107 | Pilot watch: server, backups, payment checks | J | 20 | Abreham | — | No missed backup and no unexplained failed check. |
| GOO-118 | Pilot fixes: server (continued) | J | 21 | Bethe | — | No open server problems. |
| GOO-121 | Check the night reports against the restaurant’s own count | J | 21 | Abreham | — | The night reports match the restaurant’s own count. |

### Exit

- [ ] Every test above passes.
- [ ] The handover document is complete, and checked by someone who did not write it.
- [ ] The partner API is in Goom Verify production (end of Sprint 18).
- [ ] The pilot server runs, backs up, and checks a real receipt (Sprint 19).
- [ ] A full week of real service in at least one branch.
- [ ] The night reports match the restaurant's own count.

### Watch for

- **The security pass verifies; it does not discover.** That only holds if rule 1 was followed
  from B1. A route added with the wrong level is a bug on the day it is added.
- **A fix during the pilot goes through the same checklist** as any other change, tests included.

---

## 10. Gates and the critical path

A gate is a point where another lane is waiting.

| Gate | When | What must be ready | Who waits |
|---|---|---|---|
| Phase 1 contract | End of Sprint 2 (B1) | Approved by Abreham *(done 2026-12-12)* | The app and the pages, for Sprint 3 |
| Phase 2 contract | End of Sprint 5 (B2) | Approved by Abreham *(done 2026-12-12)* | The app and the pages, for Sprint 6 |
| Buzz relay | End of Sprint 7 (B3) | A test buzz reaches a locked Android phone | Real-phone tests in Sprints 8 and 9 |
| Partner API on staging | End of Sprint 8 (B3) | The test server checks a real receipt | Payments, from Sprint 10 |
| Phase 3 contract | End of Sprint 9 (B3) | Approved by Abreham *(done 2026-12-12)* | Payments in the app and the pages |
| Phase 4 contract | End of Sprint 12 (B4) | Approved by Abreham *(done 2026-12-12)* | Stock and rating screens |
| Phase 5 contract | End of Sprint 14 (B5) | Approved by Abreham *(done 2026-12-12)* | The owner dashboard |
| Partner API in production | End of Sprint 18 (B6) | A test cafe checks a real receipt | The pilot install |
| Pilot live | Sprint 19 (B6) | The pilot server runs, backs up and checks | Everyone |

**The chain that cannot slip:**

```
contract 1 ─► logins ─► setup data ─► contract 2 ─► events ─► orders ─► requests ─► safety net
                                                                                        │
partner API (Goom Verify) ─► staging ──────────────────────────────────────────────►  payments ─► security pass ─► package ─► pilot
```

Inside the backend, these pieces are needed by more than one later phase. They are built once,
early, and never reshaped:

| Piece | Built in | Used by |
|---|---|---|
| The transaction helper, and "one action, one transaction" | B1 | Every phase |
| The five levels on every route | B1 | Every phase; the security pass in B6 |
| The audit function | B2 | B2 to B5 |
| The setup test's data | B2 | The tests of B3, B4 and B5, and every demo |
| The clock that tests can set | B2 | Join codes, the safety net, buzz grouping, the 30-minute rule, the night report |
| Events, and their order | B3 | B3 to B5 |
| The job runner | B3 | B3 to B5 |
| The "take stock" hook in confirming | B3 | B5 |
| Sales part, rounding and tip kept apart on each payment | B4 | The night report in B5 |

---

## 11. Points to settle

The design documents do not answer these, and each one blocks a phase if it is left open. Each
has a suggestion. Product questions go to Bisrat Beriso; technical ones to Abreham, who owns the
server.

| # | Point | Who | Settle by | Suggestion |
|---|---|---|---|---|
| 1 | **How the first owner is created.** Nobody can log in to an empty database. | Abreham | B1 | A command, `goomcafe setup`, that creates the cafe and the owner and prints the first password once. |
| 2 | **How long a login lasts, and how it is renewed.** A waiter works a whole shift on one login. | Abreham | B1 | A joined phone stays logged in until the phone is removed or the PIN changes; the PIN is asked again when the app is opened. A page's login ends after a quiet period. |
| 3 | **Where the pages keep the login.** A browser's own open line (`EventSource`) cannot send a login header, so a token kept in the page's memory cannot open `/events`. | Abreham | B1 | A cookie that scripts cannot read and other sites cannot send, for the staff pages. The app sends its token in a header. *(Written into the phase 2 contract, 0.4.0, and confirmed by Abreham on 2026-12-12.)* |
| 4 | **May a manager or the owner do a waiter's actions:** confirm an order, take a payment? | Product | B1 | Yes. In a small branch the manager also serves. The credit goes to whoever did it. |
| 5 | **The fake Goom Verify and "already used".** The build plan lists it among the fake's answers; the technical design says Goom Verify never gives it. | Abreham | B1 | Follow the technical design. The fake has no such answer, and the core's own list is tested in the core. |
| 6 | **Where the relay and the fake Goom Verify live.** The build plan names one repository for everything; this one holds the backend. | Abreham | B1 | Here, as `relay/` and `fake-goomverify/`, each its own Go module. |
| 7 | **The choices made for the skeleton.** | Abreham | B1 | Listed in `server/ARCHITECTURE.md`, section 8. |
| 8 | **What "the current shift" is.** By the clock (a start and an end time), or opened and closed by the manager. | Product | B1, in the phase 1 contract | Opened and closed by the manager. A shift by the clock sends requests to a waiter who has gone home when service runs late. *(Written into the phase 1 contract, and confirmed by Abreham on 2026-12-12.)* |
| 9 | **Giving the shared menu to a branch that already has its copy.** Replace the copy, add what is new, or refuse. | Product | B1, in the phase 1 contract | Add what is new, and leave the branch's own prices and edits. Never replace without asking. *(Written into the phase 1 contract, and confirmed by Abreham on 2026-12-12.)* |
| 10 | **Where the sticker sheet is made.** On the server, which then needs a PDF package; or on the manager's page, from QR pictures the server gives. | Abreham | B2 | On the page, as the reports are. The server then needs no PDF package at all. *(Written into the phase 1 contract, and confirmed by Abreham on 2026-12-12. Changed in part on 2026-12-13: until the manager's page is built, the command `goomcafe stickers` writes the PDF on the cafe's server, GOO-125.)* |
| 11 | **What Goom Verify answers when it refuses a key:** switched off, over the hourly limit, or used from another address. The core must tell these apart from a slow bank, and version 1 of the partner API never changes once it is released. | Abreham | B2, before the partner API reaches staging | Three separate codes. The core shows "checks are off" for the first, "try again" for the second, and raises an alert for the third. |
| 12 | **Which price an order item keeps.** The price when the guest ordered, or the price when the waiter confirmed. | Product | B2, in the phase 2 contract | The price the guest saw when they ordered. *(Written into the phase 2 contract, 0.4.0, and confirmed by Abreham on 2026-12-12. Built in GOO-8.)* |
| 13 | **A waiter refuses an item as "sold out". Is the item then marked sold out on the menu?** If not, the next guest orders it too. | Product | B2, in the phase 2 contract | Yes, for that branch, until a manager marks it available again. It is logged with the waiter's name. *(Written into the phase 2 contract, 0.4.0, and confirmed by Abreham on 2026-12-12.)* |
| 14 | **When a call that nobody tapped again counts as handled.** Without an end, a call an hour later counts as "called again" against the waiter. | Product | B2, in the phase 2 contract | 3 minutes after the 2-minute rest, with no new tap: the same 3 minutes that end an all-waiters alert. A later tap starts a new call. *(Written into the phase 2 contract, 0.4.0, and confirmed by Abreham on 2026-12-12. Built in GOO-63.)* |
| 15 | **What a guest phone may see.** The sticker's address is the only key, and an earlier guest still has it. | Product | B2, in the phase 2 contract | A phone is attached to one visit: the one open when it opened the sticker. It keeps that visit after it closes (Paid, the rating), and reaches the table's next visit only by opening the sticker again. A sticker that is abused is replaced. *(Written into the phase 2 contract, 0.4.0, and confirmed by Abreham on 2026-12-12.)* |
| 16 | **Is a waiter with the app open buzzed?** The design says an open app needs no buzz. The server sees an open line, but a line can look open for a while after the phone locks. | Abreham, with Bisrat Beriso | B2, in the phase 2 contract | Always send the buzz. The app hides it when it is on screen. *(Written into the phase 2 contract, 0.4.0, and confirmed by Abreham on 2026-12-12.)* |
| 17 | **The kitchen and the bar.** If printers are chosen, the print helper is a new kind of screen on the open line, with its own login. | Product | Sprint 2 | The product decision already planned for Sprint 2. |
| 18 | **What "without slowing down" means** for 300 open lines and for the rush hour. | Abreham | B3, before the load test | 95% of the API answers inside 300 ms and 99% inside 1 second during the test; every event reaches the staff's lines within 1 second; no unexpected answer. *(Decided by Abreham on 2026-12-12. The rush-hour test checks it, GOO-27.)* |
| 19 | **Do rounding and the tip apply to cash and "not checked" payments?** | Product | B3, in the phase 3 contract | Yes: one rule for all three ways. The waiter enters the amount they received. *Written so in the phase 3 contract, and confirmed by Abreham on 2026-12-12.* |
| 20 | **The answers of a payment check: results or errors?** | Abreham | B3, in the phase 3 contract | Results. The check answers 200 with a `result`: verified, already_used, not_found, wrong_account, old_receipt, bank_slow, bank_down, invalid, checks_off, over_limit, unreachable. They are expected outcomes with their own screens, not failures. *Written so in the phase 3 contract, and confirmed by Abreham on 2026-12-12.* |
| 21 | **Stars: one rating per visit, or one per guest phone?** | Product | B4, in the phase 4 contract | One per guest phone, so that every guest at the table can rate. The waiter's average counts each one. *(Written into the phase 4 contract, 0.6.0, and confirmed by Abreham on 2026-12-12.)* |
| 22 | **How the recipe of an item, its size and its options combine.** | Abreham | B4, in the phase 4 contract | A size's lines replace the item's. An option's lines are added, and may be negative ("no onion" takes the onion back off). *(Written into the phase 4 contract, 0.6.0, and confirmed by Abreham on 2026-12-12.)* |
| 23 | **The "refused-back" kind of stock movement.** The technical design lists it, but a refused item never took stock: stock is taken at confirmation. | Abreham | B4, in the phase 4 contract | Drop the kind. Keep sold, cancelled, delivered, counted and waste. *(Written into the phase 4 contract, 0.6.0, and confirmed by Abreham on 2026-12-12.)* |
| 24 | **Where a branch's day ends, and a table open across it.** | Product | B5, in the phase 5 contract | The day ends at the closing time. A payment counts on the day it was taken; a table still open is listed as open. *(Written into the phase 5 contract, 0.16.0, and confirmed by Abreham on 2026-12-12.)* |
| 25 | **Photos are outside the database.** The backup must include their folder. | Abreham | B6 | Back the folder up with the database, and include it in the restore test. |

---

## 12. Every backend task, by class and phase

Every backend issue in Linear appears once in a phase's task table above. This table shows the
same issues by class (section 2) and phase.

| Class | B1 | B2 | B3 | B4 | B5 | B6 | Tasks |
|---|---|---|---|---|---|---|---|
| **A · Platform** | GOO-11, GOO-14 | — | — | GOO-117 | GOO-98 | — | 4 |
| **B · Identity and access** | GOO-44, GOO-60 | GOO-88 | — | GOO-163 | — | — | 4 |
| **C · Cafe setup** | — | GOO-86, GOO-123, GOO-127, GOO-125, GOO-152, GOO-153 | — | — | — | — | 6 |
| **D · Live service** | — | — | GOO-6, GOO-8, GOO-32, GOO-36, GOO-63 | GOO-164, GOO-165, GOO-166, GOO-169 | — | — | 9 |
| **E · Money** | — | — | — | GOO-114, GOO-144, GOO-145, GOO-146, GOO-5, GOO-7, GOO-10, GOO-167, GOO-168 | — | — | 9 |
| **F · Stock and ratings** | — | — | — | — | GOO-47, GOO-48, GOO-55, GOO-53, GOO-93 | — | 5 |
| **G · Records and reports** | — | GOO-87 | — | — | GOO-49, GOO-62, GOO-94, GOO-95, GOO-134, GOO-135 | — | 7 |
| **H · Connections** | GOO-18, GOO-71 | GOO-108, GOO-128, GOO-155 | GOO-12, GOO-15, GOO-39, GOO-67, GOO-70 | GOO-112, GOO-120, GOO-17, GOO-161 | — | GOO-46 | 15 |
| **I · Contract and quality** | GOO-26, GOO-65 | GOO-154 | GOO-96, GOO-97, GOO-99 | GOO-147, GOO-13, GOO-162 | GOO-57 | GOO-9, GOO-41 | 12 |
| **J · Delivery and operations** | GOO-24, GOO-68 | — | — | GOO-170 | — | GOO-16, GOO-20, GOO-43, GOO-45, GOO-74, GOO-72, GOO-105, GOO-107, GOO-118, GOO-121 | 13 |
| **Tasks** | 10 | 12 | 13 | 23 | 13 | 13 | **84** |

**Per phase:** B1 10 · B2 12 · B3 13 · B4 23 · B5 13 · B6 13 · 84 in all.

**Per person:** Bethe does 45, Abreham does 35, Bisrat Beriso does 4. Abreham owns all of them.

Nine of these tasks are done in the Goom Verify repositories:
GOO-18, GOO-108, GOO-128, GOO-155, GOO-15, GOO-67, GOO-120, GOO-17, GOO-46.
One exists only if printers are chosen for the kitchen and the bar: GOO-70.
