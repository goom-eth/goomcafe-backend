# Reply to the web handoff of 16 December 2026

This answers `docs/backend-handoff-2026-12-16.md` in goomcafe-Website (staging). Everything
marked **done** is in **contract 0.28.0** and built in the server, with tests. Shapes are in
`contract/openapi.yaml`; this note says only what changed from your proposals.

| # | Answer | What the server does |
|---|---|---|
| A1 | **Done, one change** | See below |
| A2 | **Done** | "Bill please" rests **4 minutes**; "call the waiter" stays at 2. `resting_until` shows it. Refusing the bill before a confirmed order already held: a table has a visit only after a person confirms an order, and `bill` without a visit is `409 visit_not_open` |
| B1 | **Done, changed** | `lines: [{item_id, name, name_am, qty}]` on each night-report order. One line per dish, sizes added together; `name` has no size. `item_id` is the stable menu id, so group by it, not by name |
| B2 | **Done** | `PUT /cafe/logo` (body is the picture, as a dish's photo), `DELETE /cafe/logo`, `logo_url` on `GET /cafe`. The owner or any manager. Audit: `cafe.logo_set`, `cafe.logo_removed` |
| B3 | **Done** | `GET /manage/orders` now answers `choices: {waiters, paid_with, tables}`, taken from every order of the days asked, whatever the other filters. The second call with `limit=200` can go |
| C1 | **Done** | `code` on each guest order: `null` until a person confirms it, then the order's code. The server makes it (4 letters, no I or O), unique per branch per Addis day, as you suggested |
| C2 | **Done** | `item_id` on each guest order item |
| C3 | **Not built yet** | Shared unsent picks need a new table and calls. Not in this release; see below |
| C4 | **Done** | `GET /guest/tables/{code}`: `cafe.logo_url`, `branch.name_am`, `branch.cover_url`. The cover is set with `PUT` / `DELETE /branches/{id}/cover` (a manager, own branch; the owner, any). `name_am` is set with `PATCH /branches/{id}` (owner) and is on `GET /branches` |
| C5 | **Done** | Before the table has a visit, every phone at the table sees every order there that is in no visit (waiting, or refused), with `mine` marking its own, and their requests. Each phone there gets the events too |
| D1 | **Half done** | Guests are told at once: a `bank_accounts.changed` event to every guest phone of every branch, so the pay screen reads `GET /guest/bill` again. Old page: send back `changed_at` in `PUT /bank-accounts`; a list changed since is `409 accounts_changed`. Left out, the last save wins. The second step (PIN or SMS) and telling the owner are **not decided**: questions for the owner |
| D2 | **Already in the contract, different shapes** | Calendar: `PATCH /cafe {calendar}` (owner), read on `GET /cafe`; only `ethiopian` or `gregorian`, there is no "follow the language" value. Password: `PUT /me/password` (owner). PIN: `PUT /me/pin`. Please use these paths |
| D3 | **Not planned** | No year view is wanted yet. Ask when it is |

## A1: how long a guest sees a visit

- Open visit: shown, no time limit.
- Closed (paid, or closed unpaid): shown for **2 hours** from `closed_at`, then the phone is in no
  visit: `GET /guest/visit` has `visit: null` and no orders; `GET /guest/bill` and
  `GET /guest/rating` answer `409 visit_not_open`.
- An open visit where nothing happened for **6 hours** (no order sent or handled, no tap, no
  "bill please") is over **for guests**: phones let go of it, and a phone that opens the sticker
  does not join it.

**What is different from your proposal:** the server does not close that 6-hour visit. Closing
a bill without a person would put an unpaid amount in the reports on its own, and only the owner
or a manager may close a bill unpaid, with a reason. So the staff still see the table open. If a
waiter then confirms a new guest's order at that table, the order joins the old bill (as it does
today), and that guest's phone sees the old orders. **Question for Bisrat:** should the server
close such a visit by itself (as "closed unpaid", reason "no activity for 6 hours"), or warn the
manager on Live instead?

## C3: shared picks

Not in 0.28.0. It needs its own table, `POST`/`DELETE` calls for a pick, an event, and a rule for
"ordered once" (an order sent from picks another phone changed is refused). It is the next guest
task if you still want it.
