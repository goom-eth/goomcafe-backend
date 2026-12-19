# Goom Cafe: where it stands, and the plan

**As of 18 December 2026.** What is deployed, how to run it, what was decided, what the security
and performance review found, and what is left, in order. Secrets are named here, never written.

---

## 1. What is live

| Part | Address | Where it runs | Built from |
|---|---|---|---|
| **The website** (guest page and staff pages) | **https://goomcafe.goom.et** (also `goomcafe-test.vercel.app`) | Vercel, team **Goom**, project `goomcafe-test`, production | `goomcafe-Website`, branch `main` |
| **The cafe server** (API) | `https://goomcafe-server-production.up.railway.app` | Railway, project `goomcafe-test`, service `goomcafe-server` | `goomcafe-backend/server`, deployed from a developer's machine |
| **The database** | private (no public address) | Railway, service `Postgres` (PostgreSQL 18), with its own volume | Railway's template |
| **The buzz relay** | `https://goomcafe-relay-production.up.railway.app` | Railway, service `goomcafe-relay` | `goomcafe-backend/relay` |
| **Goom Verify** (payment checks) | `https://api.goomverify.et` | Goom Verify's own servers | — |
| **Google (Firebase)** (wakes the waiters' phones) | — | Firebase project `goom-cafe` | — |
| **App releases** | **https://t.me/GoomCafe** | Telegram | — |

**How a request travels:**

```
guest's phone / manager's browser ──► goomcafe.goom.et (Vercel) ──/api/…──► goomcafe-server (Railway) ──► Postgres (Railway)
waiter app ────────────────────────────────────────────────────────────────► goomcafe-server
goomcafe-server ──► api.goomverify.et      (payment checks, bank list every minute)
goomcafe-server ──► goomcafe-relay ──► Google ──► the waiter's locked phone   (buzzes)
waiter app ──► goomcafe-server /api/v1/app/latest ──► "Open in Telegram" ──► t.me/GoomCafe/<post>
```

**The real cafe is created** (18 December, `goomcafe setup`), with stand-in details to change
when the customer's are known: cafe "Goom Cafe", Ethiopian calendar, VAT 15%, owner "Owner",
sign-in phone 0900000000 (+251900000000). The first password was given in the chat, not written
here. **One branch, "Abebe"** (19 December): the
menu (72 dishes, also the cafe's menu), 26 tables with their stickers, one manager, one waiter and the shifts.
Its test orders and payments, and the whole "Main" branch, were wiped that day; the backup from just
before is on the developer's machine (`goomcafe-backups`), not in the repo. Later that day every order,
payment and stock record (ingredients and recipes too) and two switched-off waiters were cleared the
same way, then the whole history (changes, events, daily reports); the owner had that backup deleted. Two bank accounts are set. The owner changes the name, calendar, phone and password
on Settings; the owner's name and the VAT rate have no page yet (change them in the database).
The stored keys and Goom Verify's bank list are kept. The test cafe was wiped before.

**Wiping a cafe's data, for next time.** In one transaction: disable the trigger
`audit_log_no_truncate`; `TRUNCATE` every table but `cafe_keys`, `banks`, `banks_heard` and
`goose_db_version` `RESTART IDENTITY CASCADE`; **put back the two tables that always hold one
row**: `INSERT INTO bank_account_list DEFAULT VALUES` and `INSERT INTO buzz_cursor (last_event_id)
VALUES (0)`; enable the trigger again. The wipe of 18 December missed those two rows: Bank accounts
answered 500 and no phone buzzed, until migration 00045 put them back. After a wipe, open Bank
accounts and look for "job failed" in the server's log: `/readyz` does not see this.

**The address people use is https://goomcafe.goom.et.** Its front page opens the staff pages
(`/` redirects to `/staff/`); guests arrive through their table's sticker, `/t/<code>`, and the
server prints `https://goomcafe.goom.et/t/<code>` on the stickers (`GOOMCAFE_PUBLIC_URL`).

**The app update is announced:** `/api/v1/app/latest` answers 1.0.6, build 7, post
https://t.me/GoomCafe/9 (`GoomCafe-1.0.6.apk`, set 19 December; before it 1.0.5, post /8). Post /6 holds the first APK,
1.0.0+1; phones on it offer the update within 10 minutes (section 3.5).

**A second, older test server exists:** `goomcafe-backend-production.up.railway.app`. It is not in
the `goomcafe-test` project, and it redeploys by itself from `goomcafe-backend` `main`. The
website's `staging` branch still points at it.

### Tested end to end on 18 December 2026

A whole visit, through the website and the server: owner and manager logins with cookies, a
branch, menu, waiter, table and shift; a guest's order through the sticker; the live line through
Vercel (an order on screen in about 0.4 s, the line held 5 minutes); the waiter's confirmation; a
made-up receipt answered by the real Goom Verify; cash; stars; a report that balances; logout. A
buzz went server → relay → Google, which refused the made-up phone as it should. 54 of 56 checks
passed; the 2 failures were one gap, now fixed (section 4).

**Not yet tested:** a real waiter app (APK) against this server, a real phone buzzing, a real bank
receipt.

---

## 2. Settings and secrets

Names only. The values are in Railway (and Vercel); never in git or chat.

| Service | Settings |
|---|---|
| `goomcafe-server` | `GOOMCAFE_ENV=prod`, `GOOMCAFE_HTTP_ADDR=:8080`, `PORT=8080`, `GOOMCAFE_DATABASE_URL` (Railway's reference to `Postgres`), `GOOMCAFE_PUBLIC_URL=https://goomcafe.goom.et` (the stickers' address), `GOOMCAFE_TRUSTED_PROXY` (Railway's private ranges), `GOOMCAFE_DATA_DIR=/data` (a volume), `GOOMCAFE_GOOMVERIFY_URL`, `GOOMCAFE_BUZZ_URL`, **secrets** `GOOMCAFE_AUTH_KEY`, `GOOMCAFE_SECRET_KEY` |
| `goomcafe-relay` | `RELAY_SENDER=fcm`, `PORT=8091`, `RELAY_TRUSTED_PROXY`, `RELAY_CAFES` (the cafe's key's SHA-256, from any address), **secret** `RELAY_GOOGLE_KEY` (Google's service account key) |
| Deploy settings (`goomcafe-server`) | Pre-deploy command `/goomcafe migrate up`; health check `/readyz` |

**Stored in the database, sealed with `GOOMCAFE_SECRET_KEY`:** the Goom Verify partner key and the
cafe's buzz key (`goomcafe keys status` lists them). Changing `GOOMCAFE_SECRET_KEY` makes them
unreadable: store them again.

**Secrets that were shared in chat, to replace** (section 6, step 9): the Railway account
password, the Goom Verify partner key, and Google's service account key.

---

## 3. How to run it

### 3.1 Deploy a new version of the server

From `goomcafe-backend/server`, linked to `goomcafe-server` (`railway status` shows it):

```
railway up --service goomcafe-server --ci
```

Railway builds `server/Dockerfile`, runs the migrations first (the pre-deploy command), and only
sends traffic once `/readyz` answers. **Push to `main` first**: the code on Railway should be the
code on GitHub.

### 3.2 Create the cafe and its owner (once)

Decided on 18 December 2026: the first account is made with the existing command,
`goomcafe setup`; there is no sign-up page. It creates the cafe and the owner, and prints the
owner's password **once**.

The database has no public address, so open one for the few seconds it takes:

1. Make a temporary address for `Postgres` (Railway's API, `tcpProxyCreate`, port 5432), or in the
   dashboard: *Postgres → Settings → Networking → TCP proxy*.
2. From `goomcafe-backend/server`, with the database's password from Railway (never printed):
   ```
   GOOMCAFE_DATABASE_URL="postgres://postgres:<password>@<proxy host>:<port>/railway?sslmode=require" \
     go run ./cmd/goomcafe setup -cafe "<the cafe's name>" -calendar ethiopian -vat 15 \
       -owner "<the owner's name>" -phone <the owner's mobile>
   ```
3. **Delete the temporary address** at once, and check that it no longer connects.
4. Give the owner the printed phone and password, and nobody else. The owner should change it
   (`PUT /me/password`, on the staff pages' Settings).

The owner then adds branches, managers and waiters on the staff pages.

### 3.3 Store or replace a key

Same temporary address, with the server's `GOOMCAFE_SECRET_KEY` from Railway, and **`GOOMCAFE_ENV=prod`**
(without it the command quietly uses the public development key, and the server cannot open the
stored key):

```
GOOMCAFE_ENV=prod GOOMCAFE_DATABASE_URL=… GOOMCAFE_SECRET_KEY=… go run ./cmd/goomcafe keys set goomverify < gv.key
GOOMCAFE_ENV=prod GOOMCAFE_DATABASE_URL=… GOOMCAFE_SECRET_KEY=… go run ./cmd/goomcafe keys set buzz < buzz.key
```

A new buzz key also needs its SHA-256 in the relay's `RELAY_CAFES`. On Windows, make keys with
`openssl rand -base64 48 | tr -d '\r\n'`: a stray carriage return breaks the key.

### 3.4 Deploy the website

Pushes to `main` do **not** deploy by themselves: on Vercel's free plan a push whose author is not
the Vercel account is blocked. Deploy from a clean copy of the commit, as the Vercel account:

```
git archive <commit> | tar -x -C <empty folder>
cd <empty folder>
vercel link --yes --project goomcafe-test --scope goom5
vercel deploy --prod --yes --scope goom5
```

`main`'s `vercel.json` sends `/api` and `/photos` to `goomcafe-server`; `staging`'s to the older
server. Keep the two addresses apart when merging `staging` into `main` (`DEPLOY.md`).

### 3.5 Release the waiter app

Through **t.me/GoomCafe**: post the APK, then set `GOOMCAFE_APP_VERSION`, `GOOMCAFE_APP_BUILD`,
`GOOMCAFE_APP_CHANNEL_URL` (the post) and optionally `GOOMCAFE_APP_NOTES` on `goomcafe-server`.
Every waiter's app offers it within 10 minutes. Step by step: [APP-RELEASE.md](APP-RELEASE.md).

**Building the APK** (from the app's `main`, on the machine that holds the release key, 3.7):

```
powershell -File tool/build_cafe.ps1 -ServerUrl https://goomcafe.goom.et -CafeName "Goom Cafe" `
    -Version 1.0.4 -Build 5 -Notes "What is new"
```

The build number must go up with every release: phones compare it. The script writes
`dist/goomcafe.goom.et/`: the APK, its `SHA256.txt` and `symbols-<build>/` (keep them: they read
this build's crash reports). Its `latest.json` is for a server that holds the APK itself: not used
(Telegram only). Without `android/key.properties` the script refuses to build a cafe's app.

The app talks to `https://goomcafe.goom.et`, so its requests, like the website's, reach the server
through Vercel (section 5, item 8).

### 3.7 The release signing key

Every build of the waiter app is signed with **one key**, made on 18 December 2026. Android
installs an update over the app only when it is signed with the same key.

| | |
|---|---|
| Where | `C:\Users\abreh\goomcafe-signing\goomcafe-release.jks` on the machine that made it, with `key.properties.backup` (its password) beside it; `android/key.properties` in the app's folder points at it. None of them is in git |
| Alias | `goomcafe` (PKCS12, RSA 4096, valid until December 2056) |
| Its certificate's SHA-256 | `31:E4:69:51:0F:5A:B3:38:7B:CA:12:76:4D:3B:52:88:3A:BC:2C:42:99:78:10:C6:9F:8A:20:55:18:FB:2A:AE` |

- **Back it up now**: the `.jks` file and its password, in the company's password manager and on
  an offline copy. Lost, every waiter must uninstall the app and install it again, and loses
  nothing else (the data is on the server).
- **Never in git or chat.** Whoever has it can publish an update every waiter's phone accepts.
- To build on another machine, copy the `.jks` there and write that machine's
  `android/key.properties` (`storeFile`, `storePassword`, `keyAlias=goomcafe`, `keyPassword`).

### 3.6 Deploy the relay

From `goomcafe-backend/server` (or any folder linked to the project):

```
railway up ../relay --path-as-root --service goomcafe-relay --ci
```

Creating a service with `railway add` links the current folder to the new service: link
`server/` back to `goomcafe-server` afterwards (`railway service link goomcafe-server`).

---

## 4. What changed on 18 December 2026

| What | Where | State |
|---|---|---|
| The shared basket taken out (contract 0.29.0), migration 00043 drops its tables | backend `ff3eec3` | Pushed, deployed |
| The relay reads Google's key from a setting (`RELAY_GOOGLE_KEY`), for Railway | backend `4379220` | Pushed, deployed |
| Another website may not log in (contract 0.29.1) | backend `b55549a` | Pushed, deployed on both servers |
| The website's production (`main`) points at `goomcafe-server` | website `3476730` | Pushed, deployed |
| **App updates through Telegram** (contract 0.30.0): the server's `APP_*` settings; the app's "Open in Telegram"; [APP-RELEASE.md](APP-RELEASE.md) | backend `7740d99` (`main`); app `2761776` | Pushed; the server deployed |
| The app's `main` takes Bisrat's branch `goomdevelopers/goo-30-flutter-waiter-app-project` (Firebase buzzes, paying from the table, Telegram updates), a fast-forward | app `2761776` | Pushed |
| The release signing key (3.7), and the first production APK: `goomcafe-goomcafe.goom.et-1.0.0+1.apk`, 63.3 MB, package `et.goomcafe.app`, against `https://goomcafe.goom.et`, SHA-256 `28b3f1e72a26259daecfd9b233328bdbd711cb865e588ac350bea9cbac1215bd` | built from app `main` at `368a8ad` (Flutter 3.47.5's lock and Gradle flags); the file is in the app's `dist/goomcafe.goom.et/` | Built and checked (the release key's signature, the server built in); superseded by 1.0.1+2 |
| **The app's icon**: Goom Verify's g (its exact shape), neon lime `#CBFF3D` on black `#111111`; an adaptive icon with a themed (monochrome) layer; `tool/make_app_icon.py` makes it, `assets/brand/` holds the SVG and a 512 px picture for the Telegram channel. **APK 1.0.1+2** carries it: `goomcafe-goomcafe.goom.et-1.0.1+2.apk`, 63.3 MB, SHA-256 `26968b68c99d31267c370405da0cfca18cf2bf818ebd7980e46c24ad5a605b67` | built from app `main` at `5795069` | Built and checked (the release key, the adaptive icon); never posted: superseded by 1.0.2+3 |
| **The mark on the app's sign-in screen** (`GoomMark`, drawn from the icon's own shape, above "Goom Cafe"), and **APK 1.0.2+3**: `goomcafe-goomcafe.goom.et-1.0.2+3.apk`, 63.3 MB, SHA-256 `445cb7aee5af3d68bd0988ab4d646d85d2ffb5b2704f878ed3a3df075546aeb3` | app `main` at `0cb461c` | Built and checked (package `et.goomcafe.app`, version code 3, the release key); never posted: superseded by 1.0.3+4 |
| **Every order has a number of its day** (contract 0.31.0, migration 00044): 1, 2, 3… for each branch's Addis day, given by the database with the code; refused orders count; moved items keep their order's number; old orders were numbered by when sent. On Live, Orders (its No. column, the search finds "57" or "#57"), the night report ("57 · KMTX"), the guest receipt ("57", the code under it) and the waiter app ("NEW ORDER · #57") | backend `d6e19b3`; website `4233f56`; app `8bf1420` | Server deployed (the test cafe's order is number 1), website deployed |
| **APK 1.0.3+4**: the order numbers, the mark on the sign-in screen, the new icon. `GoomCafe-1.0.3.apk` (the build script names APKs `GoomCafe-<version>.apk` since app `15ce0b1`), 63.3 MB, SHA-256 `6e9109ab8705f4576fff3656ff00cca497377a8970f9af8b8beecf04e8fb8cb6`. Needs a server with order numbers (0.31.0) | app `main` at `8bf1420` | Built and checked (version code 4, the release key); **posted: https://t.me/GoomCafe/7**, named in the `APP_*` settings (`/app/latest` answers it) |
| **The website's mark**: the same g beside the cafe's name (when the cafe has no logo of its own) and as the favicon of the staff and guest pages | website `db88d4a` (`main`) | Pushed, deployed |
| **Orders numbered 1, 2, 3…** instead of the order code; the row or its number opens the order, whose panel is titled "Order {code}"; the code stays searchable | website `db88d4a` (`main`) | Pushed, deployed |
| A test cafe, "Goom Test Cafe", seeded on the live database (section 1) | live database | Wiped on 18 December: the database is empty but for the keys and the bank list |
| **One number for a table's whole visit** (contract 0.34.0, migration 00047): guests who order again keep it until the bill is settled; the next guests get the next | backend `ddae429`; website `b61515b`; app `9936d31` | Server and website deployed |
| **A dish moved to another table keeps its own number**, and that table shows both, "Order #60, #57"; what it orders next has its own (contract 0.35.0, migration 00048) | backend `1e8ba85`; website `990d080`; app: nothing to change, a test only (`9c37641`) | Server and website deployed |
| **Shifts could not be saved** once a waiter who "works all day" was switched off, moved or made a manager: the saved plan still named them, and every save was refused ("A table or a waiter is no longer here"). They are left out now, as their tables already were | backend, 19 December | Fixed |
| **Six changes the owner asked for** (19 December, contract 0.36.0, migration 00049): "See what guests see" opens the branch's menu to read (`/m/<branch>`); fasting or not need not be said (injera); a person or a branch is **deleted for good** once switched off, and their orders, payments and reports stay under their name; the cafe's **own measures** (a box = 24 pieces, a unit of its own name); Bank to bank goes only into the banks where the cafe has an account (`ours`); a call is over with "I handled it" from the first one, or when the waiter does something at the table, and its notification leaves the phone | backend `45bcaf8`; website `c6a07eb`; app `9ca6897` | Server and website deployed |
| **APK 1.0.6+7**: "I handled it" on every call, notifications that go when the thing is done (one a table), Bank to bank into the cafe's banks only. Needs the server of contract 0.36.0. `GoomCafe-1.0.6.apk`, SHA-256 `4f915f54d8f48ff9f07a358069076622696954e07d7764dc51865412c4bb4882` | app `9ca6897` | Built and checked (the release key); **posted** on https://t.me/GoomCafe/9 and named in the `APP_*` settings (19 December). The notifications are not yet tried on a real phone |
| **APK 1.0.5+6**: the number stays in sight until the bill is settled; a bar of categories on the menu, a tap goes to one. `GoomCafe-1.0.5.apk`, SHA-256 `d81cf2ffecdd7c29be47e246eca1b237bcfe76b38e1e54de4166326da03b482c`. (1.0.4+5 was built and never posted) | app `9936d31` | Built and checked (the release key); **posted** on https://t.me/GoomCafe/8 and named in the `APP_*` settings (19 December) |
| The guest's receipt and Live show the number, not the letter code | website `1f59659` | Deployed |
| **Drinks are neither fasting nor non-fasting** (contract 0.33.0, migration 00046): a menu category holds food or drinks; guests see no label on a drink and the filter never hides one; the owner says which with Edit on a category | backend `fff3eb1`; website `39504b1` | Deployed; checked on the live menu |
| **The guest page has no "How to pay"** and no account numbers: the waiter says how to pay | website `3e1066e` | Deployed |
| **Logins stay until signed out**: the waiter app 10 years (`GOOMCAFE_WAITER_TOKEN_TTL`), the staff pages a year (`GOOMCAFE_AUTH_TOKEN_TTL`; a browser keeps a cookie at most 400 days), as the server's defaults. Still ended at once by signing out, a new PIN or password, a move or a switch-off. Logins made before keep their old end | backend `f66f719`, `b60439c` | Deployed |
| **The owner changes the phone number they sign in with** on Settings, with the password now (`PUT /me/phone`, contract 0.32.0) | backend `644ff15`; website `a63a9ea` | Deployed |
| **The printed table sticker**: Print on QR codes gives each table a black-and-white sticker, 92 x 88 mm, six to an A4 page ("Table 4 │ ጠረጴዛ 4", "Scan to order", the code 50 mm, "Menu", Goom's mark) | website `c332887` | Deployed |
| The stickers open https://goomcafe.goom.et | Railway setting `GOOMCAFE_PUBLIC_URL` | Set and live |
| goomcafe.goom.et's front page opens the staff pages | website `b660f60` (`main`) | Pushed, deployed |
| Goom Verify: the partner API explained for its developer | [GOOMVERIFY-PARTNER-INTEGRATION.md](GOOMVERIFY-PARTNER-INTEGRATION.md) | Pushed with this document |
| This document | `docs/STATUS-AND-PLAN.md` | Pushed |

**Decisions:**

- No shared basket for now: each phone keeps its own picks; every phone sees an order once sent.
- The waiter app is released on **t.me/GoomCafe** only; no direct download from the server for
  now.
- The first owner is made with `goomcafe setup`; no sign-up page for now.
- **goomcafe.goom.et** is the cafe's address; its front page opens the staff pages.
- **The review's money rules and login fixes are not changed for now** (section 5, items 1 to 7):
  kept here, to decide later. That covers a printed receipt below the order's total, a waiter
  cancelling served food, "paid, not checked" in the cash check, and the PIN and login rules.

---

## 5. The review of 18 December: what is open

A security and performance review of the backend, the deployment and the money flows. **Fixed:**
another site logging in. Everything below is open. Severity is the review's.

### Before real customers and real money

**Money: a waiter can take money unseen**

1. A payment on a bill that owes nothing becomes the waiter's tip, and closes the table
   (`payments/payee.go`). Proved.
2. A waiter can set the bill to any amount with a "printed receipt", without a manager
   (`payments/receipt.go`). Proved.
3. A waiter can cancel food already served, without a manager, and no report shows it.
4. Cash recorded as "paid, not checked" never reaches the shift's cash check.

**Logins**

5. Waiter PINs can be guessed: 4-digit codes, the sign-in tells a real code from a wrong one, and
   the limits spread over many addresses. Proved.
6. Anyone can fill the server's memory with very long login codes. Proved; a one-line fix.
7. Anyone who knows the owner's phone can keep the owner locked out of logging in. Proved.

**On Railway and Vercel**

8. **The limits per address are shared by everyone**: through Vercel, every visitor reaches the
   server from Vercel's address, **the waiter app too** since it is built against
   `goomcafe.goom.et` (18 December). 120 guest requests a minute for everyone together, and a few
   wrong logins lock out every manager and waiter. The fix (plan, step 10) matters before a busy
   service.
9. **Backups:** what Railway's database keeps, and for how long, is not checked. The cafe
   server's own backup (pgBackRest, `deploy/cafe`) is not used on Railway.
10. **Fixed outgoing address:** Goom Verify's key, and the relay's cafe check, are tied to the
    server's address. Railway's is not fixed without the Pro plan; the relay therefore accepts the
    cafe's key from any address.
11. The server connects to the database as its superuser.

**Performance (measured on a year of data)**

12. The staff pages' Orders page loads the whole period on every click: 11 to 13 seconds for 3
    months of two branches.
13. The Live board reads the whole audit log (no index), slower every month.
14. The waiter's tables and the Live board work out each table's bill one by one.
15. Two guest queries read every guest phone and order ever: missing indexes.

### Later

Guest live lines without a limit per phone; full-size menu photos; Caddy compressing the live
lines (on a cafe's own server); buzzes sent inside a database transaction; slow queries not
logged; the guest-phone table never cleaned; logout from another site; no limit on wrong current
passwords; the receipt-once lock following the bank tile the waiter picked. For cafes on their own
servers (`deploy/cafe`): the database disk filling when the backup server is down, an update that
drops the database before restoring it, and no firewall or SSH hardening.

**Earlier findings, still open:** a phone that opened the page before the waiter's first order is
not told of it until it reloads; a guest phone can act at its table again 2 hours after its visit
closed, without scanning the sticker.

---

## 6. The plan

In order. The first group makes goomcafe.goom.et usable for a pilot with real staff.

### Now: a pilot on goomcafe.goom.et

1. ✅ **The stickers point at the website** (18 December): `GOOMCAFE_PUBLIC_URL=https://goomcafe.goom.et`.
2. ✅ **The front page opens the staff pages** (18 December): website `b660f60`, deployed.
3. ✅ **The Telegram update work is pushed and the server deployed** (18 December): backend
   `7740d99`; the app's `main` at `2761776` (Bisrat's branch merged), `368a8ad` with the build's
   lock and Gradle flags.
4. ✅ **The waiter app is built** (18 December): 1.0.0+1 is on https://t.me/GoomCafe/6;
   `GoomCafe-1.0.3.apk` (version 1.0.3, build 4, 63.3 MB: the new icon, the
   mark on the sign-in screen, the order numbers) is the next release, signed with the release key
   (3.7). **Posted** on https://t.me/GoomCafe/7 and named in the `APP_*` settings (18 December):
   every phone on build 1 offers the update.
5. ✅ **The cafe and its owner are created** (18 December) with stand-in details (section 1):
   put in the real ones when the customer gives them.
6. **First real tests:** a waiter signs in on an Android phone with Google Play; a guest orders
   from a sticker; the locked phone buzzes; one real receipt is checked through Goom Verify.
7. **The fixes that are a few lines each:** long login codes (5.6), payments when nothing is owed
   (5.1), and the missing indexes (5.13, 5.15).
8. **The money rules and login rules** (5.2 to 5.5, 5.7): deferred on 18 December; decide when the
   pilot shows how the cafe works. The options: a manager's PIN for a printed receipt below the
   order's total and for cancelling served food; "paid, not checked" in the cash check; one answer
   for a wrong code or PIN; weak PINs refused everywhere; a code locked after many wrong tries.
9. **Replace the secrets shared in chat:** the Railway password, the Goom Verify partner key (ask
   its developer), Google's service account key (IAM → Service accounts → goom-cafe-relay → Keys).
   Turn on two-step login for the Vercel, Railway and Telegram channel accounts.

### Before more cafes

10. **The limits behind Vercel** (5.8): read the visitor's address from what Vercel forwards, or
    give the server its own name (for example `api.goomcafe.goom.et`) for the waiter app.
11. **Backups on Railway** (5.9): turn on and test Railway's database backups, and restore one.
12. **A fixed outgoing address** (5.10), with Railway's Pro plan, registered with Goom Verify and
    the relay.
13. **Performance** (5.12, 5.14): the Orders page a page at a time in the database; the bills of
    all tables at once.
14. **A way back in for an owner who forgets the password:** a command that sets a new temporary
    one.

### Later

15. One waiter app for every cafe (the server chosen at first sign-in), instead of one build per
    cafe; a minimum build the server can require; the rest of section 5.

---

## 7. Where things are

| What | Where |
|---|---|
| How the server is built | `server/ARCHITECTURE.md` |
| The API contract | `contract/openapi.yaml` (0.30.0) |
| Running the server, tests | `server/README.md` |
| A cafe on its own Ubuntu server | `deploy/cafe/README.md` |
| The relay | `relay/README.md` |
| Releasing the app | `docs/APP-RELEASE.md` |
| Goom Verify's partner API | `contract/partner-v1.yaml`, `docs/GOOMVERIFY-PARTNER-INTEGRATION.md` |
| The security pass of 12 December | `docs/SECURITY-PASS.md` |
| The backend plan (phases B1 to B6) | `docs/BACKEND-PLAN.md` |
| The website's deployment | `goomcafe-Website/DEPLOY.md` |
