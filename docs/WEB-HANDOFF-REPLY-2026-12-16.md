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
| C3 | **Taken out** (18 December 2026, contract 0.29.0) | Built in 0.28.0, then removed: not needed for now. See below |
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

**What is different from your proposal:** in 0.28.0 the server does not close that 6-hour visit;
the staff still see the table open. If a waiter then confirms a new guest's order at that table,
the order joins the old bill (as it does today), and that guest's phone sees the old orders.

### Planned: the server ends the 6-hour visit (decided 16 December 2026, not built yet)

Agreed with Bisrat Gulelat; to be built in a later release:

- A job runs every few minutes, as the one that ends quiet calls does, and finds open visits where
  nothing happened for 6 hours (no order sent or confirmed, no tap, no "bill please").
- A visit that owes nothing is closed as **paid** (settled), as today when the last payment
  arrives.
- A visit that still owes money is closed in a **new state of its own, "closed by the system"**,
  with the reason "No activity for 6 hours". It is **not** "left without paying": that stays a
  manager's or the owner's decision, with their own reason. Reports and Live show it apart, so
  the owner can tell the two.
- **A warning first:** from 5½ hours, Live shows the table as "Closes soon: no activity" for the
  manager, who can act (take payment, close it as left without paying, or simply tap the table to
  keep it open).
- When it closes, the table is free, the next guest starts a new visit with a clean bill, and the
  guest phones see an empty table at once.

Open before building: the exact name of the new state and its Amharic wording, how the night
report and the PDF and CSV list it (a line of its own under Not paid, we suggest), and whether a
manager's tap on the table counts as activity.

## C3: the table's shared basket (taken out)

Contract 0.28.0 had one basket per table, shared by every phone. It is **taken out in 0.29.0**
(18 December 2026): not needed for now. Gone with it: the `basket` field of `GET /guest/visit`,
`POST /guest/basket/lines`, `PUT` and `DELETE /guest/basket/lines/{line_id}`,
`POST /guest/basket/send`, the `basket.changed` event and the `basket_changed` and
`basket_empty` codes.

The guest page keeps each phone's picks on the phone and sends them with `POST /guest/orders`,
as before. What every phone at the table shares is the orders once they are sent (C5).
