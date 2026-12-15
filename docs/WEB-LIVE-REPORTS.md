# The staff pages' Live, Orders and Reports (`/manage/…`)

**Approved by Abreham Nigus, 15 December 2026**, with the website as the reference: where the
website and the server differ, the server is corrected to the website, through new endpoints.

The staff pages (goomcafe-Website, for the owner and the managers) keep their Live board, their
Orders list and their Reports as they are. This is the server's side of them: **new endpoints
under `/manage/`, added beside the others. No endpoint that exists changes**: the waiter app
keeps `/events`, `/tables/…`, `/visits/…`, `/payments/…` and the rest exactly as they are.

The endpoints read the tables that exist (`orders`, `order_items`, `table_visits`, `payments`,
`check_tries`, `requests`, `ratings`, `printed_receipts`, `stock_movements`, `audit_log`,
`events`) and answer in the pages' shapes. Their actions reuse the code the waiter app's
endpoints run (the same rules, audit entries and events), so the waiter app and the guests see
what a manager does on the pages at once.

Built in stages, each tried against the pages before the next:

| Stage | What |
|---|---|
| S | Shifts: one standing plan for the morning and one for the afternoon, which the server follows by the clock |
| A | Live: the tables, their needs, the money of today, every try at paying, the waiters online, the open line, and the actions |
| B | Orders: a page of orders with its sums, and the short order code |
| C | Reports: each branch's report of a day, today included, and the owner's audit log |

## Who

The backend has three roles: owner, manager, waiter. **A manager reaches their own branch; the
owner, every branch.** A waiter gets 403 `forbidden` on every `/manage/` endpoint below. The audit
log is the owner's only. (The pages' "main manager" is not a role on the server; see the decision
at the end.)

As in stage 1, a branch the caller may not reach answers 404 before the body is read.

## Rules every answer follows

- Money is santim. Times are RFC 3339. Days are Addis Ababa days, `YYYY-MM-DD`, Gregorian.
- **Expected** is the total of the orders a waiter confirmed, **after the discounts given on
  them**: the pages show no discounts, so a discount lowers the order's `total` and is not
  "Not paid". **Paid** is what came in for them (bank, cash and not checked), tips and rounding
  apart. **Not paid** is what is still owed. Paid + Not paid = Expected.
- **What each order was paid** (`paid`): a visit's payments are counted against its confirmed
  orders, oldest order first. A settled visit has every order paid in full; a visit closed
  unpaid has what its payments covered, oldest first, and the rest is Not paid.
- A printed receipt is a record only: `printed: {number, total, by_name, at}` on an order, from
  `printed_receipts` (`saved_by`, `saved_at`). It never changes Expected. No receipt difference
  is sent anywhere.
- Long lists come a page at a time: `limit` (at most 200), `before` (the `next` of the page
  before, opaque), and the sums of everything that fits the filters, not only the page.

## Stage S: Shifts

The pages plan **one standing Morning and one standing Afternoon** for each branch: their hours
(From, To), which waiter has which tables, and the waiters who **work all day** (the same tables
in both). There is no day to pick: a saved plan repeats every day until it is saved again.

| Method and path | Answers | What it does |
|---|---|---|
| `GET /manage/branches/{b}/shifts/{date}/{morning\|afternoon}` | `ShiftPlan` | The plan of that shift: `start`, `end` (`"HH:MM"`, Addis), `assignments` (table id to waiter id), `all_day`, `since` (the day it was saved), `saved_by`, `saved_at`. Never saved: the default hours (07:00 to 15:00, 15:00 to 23:00), no tables, `since: null` |
| `PUT /manage/branches/{b}/shifts/{date}/{morning\|afternoon}` `{start, end, assignments, all_day, only_day}` | `ShiftPlan` | Saves the standing plan. A waiter working all day gets the same tables in the other shift too. Refused with 422 `validation_failed`: a table switched off or not of the branch, a person who is not a waiter of the branch switched on, an end not after the start, two shifts whose hours overlap. `only_day: true` is refused (the pages never send it) |

`{date}` is kept because the pages send it; the plan is the same for every day.

**The server follows the plan by the clock** (a job every minute), so the waiter app keeps
working as it does, through the open shift (`/branches/{b}/shifts/current`, `/me/tables`):

- At a shift's start, the server opens a shift named "Morning" or "Afternoon" with the plan's
  tables, closing the one open before. At its end it closes it. Audited in the name of the
  manager who saved the plan (`shift.opened`, `shift.closed`), as a manager's would be.
- Saving the plan of the shift that is open changes the open shift's tables at once
  (`shift.assignments_set`), so the waiters see it now.
- The endpoints that exist (`POST /shifts/{shift_id}/open` and `close` and the rest) stay; a
  branch with no plan saved is not touched by the job.

## Stage A: Live

`{b}` is a branch id. Every path starts with `/manage/branches/{b}/live`.

| Method and path | Answers | What it does |
|---|---|---|
| `GET /live` | `LiveTable[]` | Every table switched on, by number: its need (`bill_please`, `new_order`, `extra_order`, `called`, `none`) and since when, how many calls, open or not and since when, what is still owed, its waiter (`waiter_id`, `waiter_name`), the pay group it is in (`group`), and the last third call a manager cleared today |
| `GET /live/orders` | `LiveOrder[]` | Today's orders, with their code, lines, total, how each was paid and what was paid of it |
| `GET /live/money` | `{payments, records, tries}` | Today's payments (with `reference`, `payer`, `taken_by`, `settled`, `order_ids`); the money actions of today (`payment_moved`, `closed_unpaid`, with who, when, why and the orders' codes); every try at paying, refused ones too, from `check_tries` and the cash and not-checked payments |
| `GET /live/waiters` | `[{id, name, online, since}]` | The branch's waiters switched on. See the decision on "online" |
| `GET /live/events?after=N` | Server-Sent Events | The open line: `table`, `table_gone`, `order`, `order_gone`, `payment`, `record`, `try`, `waiter`, each with the **whole** changed thing, and a `: ping` comment every 15 seconds. One event may touch several things, so they are numbered from the server's event number: event N sends N×1000, N×1000+1, …; N×1000+999 means "all of event N". The numbers only grow |
| `GET /live/events/last` | `{id}` | The newest number, read before the picture |
| `GET /live/events/missed?after=N` | `{events}` | What came after `N`, oldest first. 409 `too_old` when `N` is no longer kept (24 hours) |
| `POST /live/{table}/clear` | `LiveTable[]` | Ends a third call, as `POST /requests/{request_id}/clear` |
| `PUT /live/{table}/waiter` `{staff_id}` | `LiveTable[]` | Gives the table to another waiter for the open shift. See the decision |
| `POST /live/{table}/orders` `{lines}` | `LiveTable[]` | Adds an order, confirmed at once in the caller's name, priced by the server: the waiter app's order "by mouth" |
| `POST /live/{table}/join` `{table_id}`, `DELETE /live/{table}/join` | `LiveTable[]` | Pay with another table, and undo it: the waiter app's pay groups |
| `POST /live/{table}/move-items` `{to, lines}` | `LiveTable[]` | Moves some of a table's confirmed, unpaid lines to another table. See the decision |
| `POST /live/payments/{payment}/move` `{to, reason}` | `MoneyRecord` | As `POST /payments/{payment_id}/move` |
| `POST /live/{table}/close-unpaid` `{reason}` | `MoneyRecord` | As `POST /visits/{visit_id}/close-unpaid`, for the table's open visit |

The line follows the server's `events` table, the same that feeds the waiter app's line. For
each event of the branch it sends the tables, orders, payments, records or tries it touched,
read again as a whole. It needs no table of its own.

**As built (0.23.0).** "Add order" reads the dishes from `GET /manage/branches/{b}/menu`
(stage 1), so there is no separate order menu. The actions that exist in the waiter app's
endpoints (clear, pay together, move a payment, close unpaid) run those very endpoints inside the
server, for the caller, so their rules, audit entries and events are the same. Two events are the
pages' own and never reach the waiter app's line: `try.recorded` (written by the database for
each receipt checked, refused ones too) and `waiter.online` / `waiter.offline` (a waiter's phone
opened its first line, or closed its last).

## Stage B: Orders

| Method and path | Answers | What it does |
|---|---|---|
| `GET /manage/orders?from=&to=&branch_id=&limit=&before=&paid=&waiter=&table=&q=&codes=` | `{items, next, count, all, total, paid, owed}` | The orders of the days, newest first, every branch the caller reaches (or one, `branch_id`). Each order: `code`, table (and `table_removed`), when, `confirmed`, waiter, who added it from the pages, its lines, `total`, `payment` (`unpaid`, `verified`, `cash`, `not_checked`, `left_unpaid`), `paid_with`, `paid`, `printed`. Filters as the pages send them: `paid` (paid, verified, a bank, `nc-{bank}`, cash, not checked, unpaid, left without paying, confirmed, short), a waiter, a table, part of a code, or a list of codes |

The order code: see the decision.

**As built (contract 0.24.0).** In package `liveboard` (`orders.go`), with the Live board's own
reading of an order, so both pages agree on `paid` and `payment`. Each order also carries its
`branch_id` and `table_removed`. `from` and `to` default to today and span at most 92 days;
`limit` defaults to 60; `before` is the `next` the page before gave. A visit's orders on other
days count for what each order was paid, then are left out. The filters are the website's
`fitsPaid` (`staff/src/lib/ordersLink.ts`), applied on the server; an unknown `paid` answers 422.
Every order of the days is read for the sums, so a long period of a busy branch is the slowest
call.

**Measured on a year of two busy branches (15 December 2026)**, package `yeardata`: 219,010
visits, 437,550 orders, one call at a time on a developer's machine, the database in Docker. At
first a week of Orders took 13 s, and 30 days of either page passed the server's 30-second limit.
Three causes, fixed: each visit's bill was read alone (seven queries a visit; now
`payments.OwedMany` reads them together, a visit in a group still alone), the visits' orders were
matched in a loop over every order (now grouped once), and two reads scanned whole tables
(`DayPayments` could not use its indexes; `orders` had no index by branch and time, `requests` none
by `alert_at`: migration 00040). Now:

| Call | 1 day | 7 days | 30 days | 92 days |
|---|---|---|---|---|
| `GET /manage/orders` (every branch, a page of 60 with the sums) | 0.5 s | 0.6 s | 1.2 s | 4.0 s |
| `GET /manage/night-reports` (every branch) | 0.2 s | 1.0 s | 4.1 s | |

A night report holds every order of its day, so Overview's 30 days of two branches is 12.6 MB
of JSON (about 1.8 MB as Caddy compresses it).

## Stage C: Reports and the audit log

| Method and path | Answers | What it does |
|---|---|---|
| `GET /manage/night-reports?from=&to=&branch_id=` | `NightReport[]` | One report a branch a day, today included (`closed_at: null` until the branch's closing time). Each: `due`, `rounding`, every payment (`amount`, `tip`, `method`, `bank`, `reference`, `payer`, the waiter, the orders' codes), every order of the day (as Stage B), the tables left unpaid (amount, who, why, the orders' codes), how many third calls, the tables still open, the guests' stars (`comment` is always `null`: guests give stars only), and the day's stock problems |
| `GET /manage/audit-log?from=&to=&branch_id=&person=&action=&limit=&before=` | `{items, next, count, all}` | The owner's: the changes the pages show, in the pages' words (`payment_moved`, `closed_unpaid`, `sold_out`, `back_on`, `table_moved`, `alert_cleared`, `receipt_cleared`, `item_cancelled`, `account_changed`, `person_added`, `pin_reset`), each with the table, the dish, the other person, the amount, the reason and the order's code when it has them. Read from `audit_log`; nothing new is written |

**The stock part of a report** is worked out from `stock_movements` up to the moment that
matters, so a past day never changes: missing at a count (the counts' differences), thrown away
(with the reason), a dish a person marked sold out while one of its ingredients was Low or Out
then, and what was Low or Out at the closing time with how many days it lasts at the 7 days'
use before. Quantities only.

The night reports the server already keeps (`night_reports`, `GET /branches/{b}/night-reports`)
stay as they are, for the waiter app and anyone who reads them.

**As built (contract 0.25.0).** Both in package `liveboard` (`night.go`, `audit.go`), reading
the orders and payments as Live and Orders do. A branch's days come from package `reports`
(`Reports.Days`, through `app`), so a report's day is the one the kept night report has.
`from` and `to` default to today and span at most 92 days; the owner's list is every branch
switched on. The audit log is paged by the log's own order (`before` is an entry's number), and
`count` and `all` cover the whole period. **The stock part of a report** (`stock`,
`ManageNightStock`) came with the staff pages' stock (contract 0.26.0, `docs/WEB-MENU-STOCK.md`):
package stock works it out for the day, through package app.

## Decisions (approved)

1. **The order code.** A new column `orders.code`: 4 capital letters without I and O (331,776
   codes), made by the server when any order is made (guest, waiter app or pages), unique in its
   branch for the day. The orders already there get one in the migration. The waiter app's
   endpoints do not send it.
2. **Waiters online.** A waiter is online while their phone holds the open line (`/events`).
   `since` is when that last changed (else their phone's last sign-in: `last_seen_at` is only
   written at sign-in, so it cannot say "online"). A `waiter` event goes on the line when it does.
3. **Giving a table to another waiter** changes the open shift only (`shift_assignments`, as a
   manager's `PUT /shifts/{shift_id}/assignments` would for that one table), and is audited as
   `table.waiter_changed`. With no open shift it answers 409 `no_open_shift`. The shifts planned
   for later do not change.
4. **Moving items to another table** is new on the server: the lines moved leave this table's
   visit and join the other table's open visit (opened if it has none) as a new order that keeps
   the **same code**, the same prices and the same waiter's confirmation. What stock they took
   stays taken. A table paying together, or a line already paid for, cannot move (409).
   Audited as `order_items.moved`.
5. **Main manager.** Neither the server nor the website has one any more (the website dropped it
   on 14 December 2026 to match the server), so the endpoints let the owner reach every branch
   and a manager their own.
6. **Shifts follow the website** (Stage S): a standing plan, followed by the clock.
