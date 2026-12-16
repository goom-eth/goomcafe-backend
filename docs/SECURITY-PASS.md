# The security pass (GOO-9)

Every route of the server, checked against the rules of the backend plan (section 3.3) and its
guarantees (section 3.1), on 2026-12-12. **The pass verifies; it does not hunt:** each check below
is a test of the server's (`go test ./...`), so a route added with a mistake fails on the
day it is added. `TestTheSecurityChecklistNamesEveryRoute` fails until a new route has its row here.

## What is checked, and what proves it

| Check | How it holds | Proved by |
|---|---|---|
| **The login** | Every route is registered with one of five levels (rule 1); a route cannot exist without one. The levels are kept by `access`. | `internal/platform/access` tests; `TestRoutesMatchTheContract`, against the contract's `x-access-level` |
| **The role** | A waiter cannot pass a `manager` route, nor a manager an `owner` one. A waiter passes only from a phone that joined. | `access` and `auth` tests; each feature's "who reaches" tests |
| **The branch** | A thing of another branch answers 404, as if it did not exist (rule 2). | **The walk** (below): `nobodyReaches` in `TestSettingUpACafe` |
| **Another table** | A guest's phone sees one visit of one table: its own, from its cookie (point 15). It never names a thing in a path. | `service`'s phone tests (`TestWhatAPhoneSees`); the walk calls every staff route with a guest's phone too: 401 |
| **Guest limits** | Orders and calls: 6 a minute per phone and 20 per table, then 429 `too_many`. A call rests 2 minutes; the third tap reaches every waiter. Opening a sticker is public: 120 a minute per address, and refused from another site. | `service` tests; `ratelimit` tests |
| **Payment checks** | 4 a minute per waiter, 6 at once. | `payments` tests |
| **Logins** | Wrong logins wait after 5 per login or 20 per address, from 1 second doubling to 15 minutes. | `auth` tests |
| **Size limits** | Every JSON body is read through `httpx`, at most 1 MiB, unknown fields refused; a photo at most `photos.MaxBytes`, only JPEG, PNG or WebP. No handler reads a body another way. | `httpx` and `menus` tests; a search of the code (no `r.Body` outside `httpx` and the photo reader) |
| **Secrets** | The partner key and the buzz key are stored sealed and never leave the server (rule 8). No answer holds the partner key or a password's or PIN's bcrypt hash, whoever asks. | `TestSettingUpACafe` checks every answer of the scenario; `TestTheDatabaseHoldsNoKeyInPlainText` (package `keys`) checks the keys are not in the database in plain text; `logx` tests (guarantee 5) |
| **A trace** | Every change at `manager` or `owner` leaves an audit entry by its caller (guarantee 4). | `everyChangeLeftATrace` in `TestSettingUpACafe` |

### The walk (guarantee 3)

At the end of the setup scenario, `nobodyReaches` takes one of each of Bole's things from the
database (its tables, areas, menus and their parts, staff, phones, shifts, orders and their lines,
visits, requests, ingredients, payments and pay groups) and calls **every route that names a thing
in its path**, with a body that passes the route's own checks, as three people who do not belong to
Bole: Piassa's manager, a waiter of Piassa on her phone, and a guest's phone. Each answer must be
401, 403 or 404, and none may leave an audit entry. The two routes that name a branch's things in
their body, `POST /menus` and `POST /pay-groups`, are walked the same way. Then every read with
nothing in its path is called by the two people of Piassa, and its answer must hold no ID of any of
Bole's things.

Taking one branch check away (for example `access.RequireBranch` in cancelling an item) fails the
walk at once: it was tried.

## Findings

Filed in Linear, and fixed under GOO-41 on 2026-12-13 (contract 0.19.0). None of them let one branch
reach another.

| # | Finding | Issue |
|---|---|---|
| 1 | **Stars from a photographed sticker.** Stars are one per phone (point 21), and opening a sticker is public. Someone with a photo of a sticker can open it with many phones while a visit is open, and give its waiter many stars, or many single stars, once it is paid. The limit of 120 a minute per address slows it, but does not stop it. **Fixed:** only a phone that sent an order the waiter confirmed gives stars (`did_not_order`), decided by Abreham. | GOO-171 |
| 2 | **A manager's cancel does not ask paying.** The waiter app's change of a line refuses one that would leave less owed than was paid, and settles a bill paid in part that comes to 0; a manager's cancel (`POST /order-items/{order_item_id}/cancel`) does neither, and sends no `bill.changed`. A visit can be left owing less than it paid, or owing 0 and still open. Not a leak: a money rule. **Fixed:** the cancel takes the table's lock and asks paying as the app's change does: `visit_already_settled`, `already_paid`, `bill.changed`, and a bill paid in part settled at 0. | GOO-172 |

**Accepted, by design.** What a photographed sticker lets someone do from outside the cafe, while
the table's visit is open: see that visit's orders and bill; send an order, which a waiter must
confirm; and call the waiter, up to the alert to every waiter. Rating it is no longer among them
(finding 1). Each is limited as above, and a manager replaces an abused sticker
(`POST /tables/{table_id}/sticker`), after which the old photo opens nothing new.

## Every route

`walk`: the walk above. `reads`: the reads with nothing in their path, above. `level`: the route's
level alone decides, and the caller acts on their own things. `guest`: the phone's own visit.
`limit`: public, limited per address. `events`: the open line's own tests.

| Method | Path | Level | Another branch | Proved by | ✓ |
|---|---|---|---|---|---|
| GET | `/api/v1/alerts` | staff | From the login (rule 2) | reads | ✓ |
| POST | `/api/v1/alerts/{table_id}/handled` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/app/latest` | public | No branch: limited per address | limit | ✓ |
| PATCH | `/api/v1/areas/{area_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/audit-log` | owner | The owner only | level | ✓ |
| POST | `/api/v1/auth/login/owner` | public | No branch: limited per address | limit | ✓ |
| POST | `/api/v1/auth/login/staff` | public | No branch: limited per address | limit | ✓ |
| POST | `/api/v1/auth/logout` | public | No branch: limited per address | limit | ✓ |
| GET | `/api/v1/bank-accounts` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/bank-accounts` | owner | The owner only | level | ✓ |
| GET | `/api/v1/banks` | staff | From the login (rule 2) | reads | ✓ |
| GET | `/api/v1/branch-names` | manager | Names every branch, on purpose: for moving a waiter | by design | ✓ |
| GET | `/api/v1/branches` | staff | From the login (rule 2) | reads | ✓ |
| POST | `/api/v1/branches` | owner | The owner only | level | ✓ |
| PATCH | `/api/v1/branches/{branch_id}` | owner | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/areas` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/branches/{branch_id}/areas` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/audit-log` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/banks` | staff | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/branches/{branch_id}/closing-time` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/branches/{branch_id}/cover` | manager | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/branches/{branch_id}/cover` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/devices` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/ingredients` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/branches/{branch_id}/ingredients` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/menu` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/night-reports` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/night-reports/{date}` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/ratings` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/service` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/shifts` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/branches/{branch_id}/shifts` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/shifts/current` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/staff` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/branches/{branch_id}/staff` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/stickers` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/branches/{branch_id}/stock-entries` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/stock-warnings` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/tables` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/branches/{branch_id}/tables` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/branches/{branch_id}/today` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/cafe` | staff | From the login (rule 2) | reads | ✓ |
| PATCH | `/api/v1/cafe` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/cafe/logo` | manager | The cafe's one logo, on purpose: the owner or any manager sets it (handoff B2); no branch's data | by design | ✓ |
| DELETE | `/api/v1/cafe/logo` | manager | The cafe's one logo, on purpose: the owner or any manager removes it (handoff B2); no branch's data | by design | ✓ |
| DELETE | `/api/v1/devices/{device_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/events` | staff | From the login; each event to its audience | events | ✓ |
| GET | `/api/v1/guest/bill` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| POST | `/api/v1/guest/basket/lines` | guest | The phone's own table, from its code (rule 2) | reads | ✓ |
| PUT | `/api/v1/guest/basket/lines/{line_id}` | guest | A line of another table answers 404: the query takes the phone's table | basket tests | ✓ |
| DELETE | `/api/v1/guest/basket/lines/{line_id}` | guest | A line of another table answers 404: the query takes the phone's table | basket tests | ✓ |
| POST | `/api/v1/guest/basket/send` | guest | The phone's own table, from its code (rule 2) | reads | ✓ |
| POST | `/api/v1/guest/calls` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| GET | `/api/v1/guest/events` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| POST | `/api/v1/guest/orders` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| POST | `/api/v1/guest/orders/{order_id}/remind` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| GET | `/api/v1/guest/rating` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| POST | `/api/v1/guest/rating/dishes` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| POST | `/api/v1/guest/rating/stars` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| GET | `/api/v1/guest/tables/{sticker_code}` | public | No branch: limited per address | limit | ✓ |
| POST | `/api/v1/guest/tables/{sticker_code}/join` | public | No branch: limited per address | limit | ✓ |
| GET | `/api/v1/guest/visit` | guest | The phone's own visit, from its cookie (point 15) | guest | ✓ |
| PATCH | `/api/v1/ingredients/{ingredient_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/ingredients/{ingredient_id}/movements` | manager | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/item-options/{option_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/item-options/{option_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/item-sizes/{size_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/item-sizes/{size_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/me` | staff | From the login (rule 2) | reads | ✓ |
| GET | `/api/v1/me/buzz` | staff | From the login (rule 2) | reads | ✓ |
| PUT | `/api/v1/me/buzz` | staff | The caller's own (from the login) | level | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/menu` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/menu/items` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/photo` | manager | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/photo` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/restore` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/shifts/{date}/{shift}` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/manage/branches/{branch_id}/shifts/{date}/{shift}` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live/orders` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live/money` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live/waiters` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live/events` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live/events/last` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/live/events/missed` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/live/{table_id}/clear` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/manage/branches/{branch_id}/live/{table_id}/waiter` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/live/{table_id}/orders` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/live/{table_id}/join` | manager | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/manage/branches/{branch_id}/live/{table_id}/join` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/live/{table_id}/move-items` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/live/payments/{payment_id}/move` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/live/{table_id}/close-unpaid` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/orders` | manager | The owner's every branch, a manager's own; another branch's `branch_id` answers 404 | reads | ✓ |
| GET | `/api/v1/manage/night-reports` | manager | The owner's every branch, a manager's own; another branch's `branch_id` answers 404 | reads | ✓ |
| GET | `/api/v1/manage/audit-log` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/sold-out` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/menu` | manager | The cafe menu, which every branch shares; no branch's own dishes | reads | ✓ |
| POST | `/api/v1/manage/menu/categories` | owner | The owner only | level | ✓ |
| PATCH | `/api/v1/manage/menu/categories/{category_id}` | owner | The owner only | level | ✓ |
| DELETE | `/api/v1/manage/menu/categories/{category_id}` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/manage/menu/category-order` | owner | The owner only | level | ✓ |
| POST | `/api/v1/manage/menu/items` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/manage/menu/items/{item_id}` | owner | The owner only | level | ✓ |
| DELETE | `/api/v1/manage/menu/items/{item_id}` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/manage/menu/items/{item_id}/photo` | owner | The owner only | level | ✓ |
| DELETE | `/api/v1/manage/menu/items/{item_id}/photo` | owner | The owner only | level | ✓ |
| GET | `/api/v1/manage/ingredients` | manager | The cafe's list of ingredients, which every branch shares: names and units, no stock | reads | ✓ |
| POST | `/api/v1/manage/ingredients` | manager | Adds to the cafe's list, on purpose: a branch's recipe may need a new ingredient; no stock | by design | ✓ |
| PATCH | `/api/v1/manage/ingredients/{ingredient_id}` | manager | Renames for every branch, on purpose (the pages' Ingredients list); a branch's row ID answers 404 | by design | ✓ |
| GET | `/api/v1/manage/menu/ingredient-uses` | manager | The cafe menu's recipes, which every branch shares | reads | ✓ |
| GET | `/api/v1/manage/menu/items/{item_id}/recipe` | manager | The cafe menu's recipes; a branch's dish answers 404 | reads | ✓ |
| PUT | `/api/v1/manage/menu/items/{item_id}/recipe` | owner | The owner only | level | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/menu/ingredient-uses` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/manage/branches/{branch_id}/menu/items/{item_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/manage/stock` | owner | The owner only | level | ✓ |
| GET | `/api/v1/manage/branches/{branch_id}/stock` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/stock/moves` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/stock/deliveries` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/stock/counts` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/stock/transfers` | manager | Refused: 403 or 404. Sends only from the branch of the address; the receiver may be any branch switched on, on purpose | walk | ✓ |
| POST | `/api/v1/manage/branches/{branch_id}/stock/transfers/{transfer_id}/receive` | manager | Refused: 403 or 404. Only a transfer to the branch of the address | walk | ✓ |
| DELETE | `/api/v1/manage/branches/{branch_id}/stock/transfers/{transfer_id}` | manager | Refused: 403 or 404. Only a transfer from the branch of the address | walk | ✓ |
| GET | `/api/v1/me/day` | staff | From the login (rule 2) | reads | ✓ |
| PUT | `/api/v1/me/password` | owner | The owner only | level | ✓ |
| GET | `/api/v1/me/payments` | staff | From the login (rule 2) | reads | ✓ |
| PUT | `/api/v1/me/pin` | staff | The caller's own (from the login) | level | ✓ |
| PUT | `/api/v1/me/push-token` | staff | The caller's own (from the login) | level | ✓ |
| GET | `/api/v1/me/settings` | owner | The owner only | level | ✓ |
| PATCH | `/api/v1/me/settings` | owner | The owner only | level | ✓ |
| PUT | `/api/v1/me/shift` | staff | The caller's own (from the login) | level | ✓ |
| GET | `/api/v1/me/tables` | staff | From the login (rule 2) | reads | ✓ |
| GET | `/api/v1/menu` | staff | From the login (rule 2) | reads | ✓ |
| PATCH | `/api/v1/menu-categories/{category_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/menu-items/{item_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/menu-items/{item_id}/options` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/menu-items/{item_id}/photo` | manager | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/menu-items/{item_id}/photo` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/menu-items/{item_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/menu-items/{item_id}/recipe` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/menu-items/{item_id}/sizes` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/menu/items/{item_id}/sold-out` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/menus` | manager | From the login (rule 2) | reads | ✓ |
| POST | `/api/v1/menus` | manager | Refused: its body names the branch's things; 403 or 404 | walk | ✓ |
| GET | `/api/v1/menus/{menu_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/menus/{menu_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/menus/{menu_id}/categories` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/menus/{menu_id}/give` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/menus/{menu_id}/items` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/meta` | public | No branch: limited per address | limit | ✓ |
| GET | `/api/v1/my-tables` | staff | From the login (rule 2) | reads | ✓ |
| POST | `/api/v1/my-tables/{table_id}` | staff | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/my-tables/{table_id}` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/order-items/{order_item_id}/cancel` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/orders/{order_id}/confirm` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/pay-groups` | staff | Refused: its body names the branch's things; 403 or 404 | walk | ✓ |
| GET | `/api/v1/pay-groups/{pay_group_id}` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/pay-groups/{pay_group_id}/checks` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/pay-groups/{pay_group_id}/payments` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/pay-groups/{pay_group_id}/undo` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/payments/{payment_id}/move` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/reports/price-changes` | owner | The owner only | level | ✓ |
| GET | `/api/v1/reports/receipt-differences` | owner | The owner only | level | ✓ |
| GET | `/api/v1/reports/staff` | owner | The owner only | level | ✓ |
| GET | `/api/v1/reports/today` | owner | The owner only | level | ✓ |
| POST | `/api/v1/requests/{request_id}/clear` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/requests/{request_id}/handled` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/sessions` | public | No branch: limited per address | limit | ✓ |
| DELETE | `/api/v1/sessions/current` | public | No branch: limited per address | limit | ✓ |
| GET | `/api/v1/shifts/{shift_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/shifts/{shift_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/shifts/{shift_id}/assignments` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/shifts/{shift_id}/cash` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/shifts/{shift_id}/cash/{staff_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/shifts/{shift_id}/close` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/shifts/{shift_id}/open` | manager | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/staff/{staff_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/staff/{staff_id}/move` | manager | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/staff/{staff_id}/pin` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/stock-warnings` | staff | From the login (rule 2) | reads | ✓ |
| GET | `/api/v1/tables` | staff | From the login (rule 2) | reads | ✓ |
| GET | `/api/v1/tables/{table_id}` | staff | Refused: 403 or 404 | walk | ✓ |
| PATCH | `/api/v1/tables/{table_id}` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/bill` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/by-mouth` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/help` | staff | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/tables/{table_id}/help` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/move` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/tables/{table_id}/move-to` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/orders` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/orders/confirm` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/orders/{order_id}/confirm` | staff | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/tables/{table_id}/orders/{order_id}/lines/{line_id}` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/pay-together` | staff | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/tables/{table_id}/pay-together` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/tables/{table_id}/pay-with` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/payments/cash` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/payments/check` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/payments/not-checked` | staff | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/tables/{table_id}/printed-receipt` | staff | Refused: 403 or 404 | walk | ✓ |
| DELETE | `/api/v1/tables/{table_id}/printed-receipt` | staff | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/tables/{table_id}/service` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/tables/{table_id}/sticker` | manager | Refused: 403 or 404 | walk | ✓ |
| GET | `/api/v1/visits/{visit_id}/bill` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/visits/{visit_id}/checks` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/visits/{visit_id}/close-unpaid` | manager | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/visits/{visit_id}/discounts` | staff | Refused: 403 or 404 | walk | ✓ |
| POST | `/api/v1/visits/{visit_id}/payments` | staff | Refused: 403 or 404 | walk | ✓ |
| PUT | `/api/v1/visits/{visit_id}/printed-receipt` | staff | Refused: 403 or 404 | walk | ✓ |
