# The staff pages' menu and stock (`/manage/…`)

The staff pages (goomcafe-Website, for the owner and the managers) keep their own way of
working with the menu and the stock. This is the server's side of it: **new endpoints under
`/manage/`, added beside the others. No endpoint that exists changes**: the waiter app keeps
`GET /menu`, `PUT /menu/items/{item_id}/sold-out` and the rest exactly as they are.

The data stays in the same tables, extended with new columns and tables, so what a manager
changes on the pages is what the waiter app and the guests read.

Built in stages, each with its contract first:

| Stage | What | Status |
|---|---|---|
| 1 | One cafe menu, each branch's changes to it; the dish's description, fasting, diet tags, Popular, one or many options | contract written |
| 2 | One list of ingredients for the cafe; the cafe's recipe of a dish, and a branch's own | to write |
| 3 | The stock as the pages show it: deliveries (day, supplier), counts, use and waste with a reason, Low from the last 7 days' use, what each dish used | to write |
| 4 | Sending stock to another branch: it leaves at once, arrives when the other branch says so | to write |
| 5 | The pages switched to these endpoints and tried against a test server | — |

## Stage 1: the menu

### One cafe menu

- **The cafe menu** is one shared menu (no branch), marked as the cafe's
  (`menus.cafe_menu`, one at most). **Setup makes it with four empty categories**:
  Breakfast (ቁርስ), Lunch (ምሳ), Hot drinks (ትኩስ መጠጦች), Cold drinks (ቀዝቃዛ መጠጦች), as the staff
  pages expect; the owner renames or removes them. In a cafe set up before that, the first
  change through `/manage/` makes it, audited to whoever made that change; a read writes
  nothing, so before then it reads as empty.
- **Branches that already had a menu** (given through the older `/menus` endpoints) keep it.
  `/manage/` shows it as the branch's own menu; it does not follow the cafe menu.
- **Its categories are every branch's categories.** Only the owner adds, renames, orders or
  removes them; each branch's menu follows at once.
- **Each branch serves from its own copy** (the table `menus`, `source_menu_id` = the cafe
  menu), as today. The first `/manage/branches/{branch_id}/menu` request gives the branch its
  copy when it has no menu switched on. A branch whose menu did not come from the cafe menu
  keeps it: its dishes are all its own.

### What a branch may change

- A dish of the cafe menu is on every branch's copy (`source_id` = the cafe's dish). **What a
  branch has not changed follows the cafe menu**: a change on the cafe menu is written to
  every copy in the same transaction, field by field, except the fields that branch changed.
- The fields a branch changed are kept on its row (`menu_items.changed`): any of `name`,
  `name_am`, `description`, `description_am`, `category_id`, `price_cents`, `fasting`,
  `tags`, `popular`, `sizes`, `options`, `option_choice`, `photo_url`.
- **Not offered here:** a branch removes a cafe dish from its own menu only (its row is
  switched off, the cafe's stays on). It can offer it again, or drop all its changes and
  follow the cafe menu again (`POST …/restore`).
- **Its own dishes:** a branch adds dishes that only it serves (no `source_id`).
- **Sold out** is a branch's mark, on its own row: the same column the waiter app sets.
- Removing a dish from the cafe menu switches it off on the cafe menu and on every copy.
- **Nothing is deleted.** Orders point at dishes and sizes, so a dish, a size or an option that
  goes away is switched off.

### New on a dish

`description`, `description_am`, `fasting` (required on the pages), `tags` (diet tags),
`popular`, `option_choice` (`one`: a guest picks one option at most; `many`). New columns of
`menu_items`; the endpoints that exist do not send them.

### Who

| What | Who |
|---|---|
| Read the cafe menu | the owner and every manager |
| Change the cafe menu and its categories | the owner |
| Read and change a branch's menu | the owner, and that branch's manager |
