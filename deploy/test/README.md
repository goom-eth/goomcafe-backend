# The test server

The whole Goom Cafe core with fake data, behind HTTPS, for the waiter app, the pages and the team
to try. **For now it runs on a developer's machine** (GOO-68); the same files run on a small server
later (below).

| Part | Where |
|---|---|
| The Go core, behind Caddy | `https://localhost:8443` (the API at `/api/v1`, and `/healthz`, `/readyz`) |
| The fake Goom Verify's switches | `http://127.0.0.1:8090/_fake/…` ([its README](../../fake-goomverify/README.md)) |
| The buzz relay | Inside the project only. It logs each buzz and sends nothing (`docker compose logs relay`), unless it is [started with Google](#buzzes-to-a-locked-phone) |
| PostgreSQL 16 | Inside the project only |

The staff pages and the guest page are not built yet. When they are, the core serves them (B2's
`web`), so they need no change here.

**Fake data only.** Never a cafe's real data, keys or passwords.

## Start it

Docker must be running. From this folder:

```
cp .env.example .env               then fill in the three secrets it names
docker compose up -d --build --wait
```

`migrate` brings the database to the program's version and stops; the rest keeps running. Port
8443, not 443, because Goom Verify's own Caddy may hold 443 on the same machine.

**The first owner**, once:

```
docker compose run --rm --no-deps server setup -cafe "Test Cafe" -calendar ethiopian -vat 15 -owner "Test Owner" -phone 0911234567
```

It prints the owner's password once. Keep it (in `.env`, as a comment, is fine: git ignores the
file).

**The two keys**, once: the relay's development cafe's, which works only inside this project,
and the fake Goom Verify's partner key (`GOOMCAFE_TEST_PARTNER_KEY`, `fake-partner-key` unless
you changed it).

```
echo dev-buzz-key-for-this-machine-only | docker compose exec -T server /goomcafe keys set buzz
echo fake-partner-key | docker compose exec -T server /goomcafe keys set goomverify
```

The server stores them sealed with `GOOMCAFE_TEST_SECRET_KEY`. `docker compose exec server
/goomcafe keys status` says which keys are stored. Within a minute the bank tiles
(`GET /api/v1/branches/{branch_id}/banks`) show the fake's banks.

**Check it:** `./smoke.sh 0911234567 <password>` logs in over HTTPS and asks who it is.

**The stock examples** of phase B5: `./examples.sh 0911234567 <password>` runs them against this
server, as the owner, through the API over HTTPS. A tibs recipe (250 g beef, 1 onion, 2 injera)
is entered; 2 tibs confirmed take 500 g beef and 4 injera, and cancelling one of them puts half
back; 130 injera counted against 136 is "6 missing"; a shiro confirmed with no chickpea flour is
confirmed, and the flour shows in the warnings. Each run makes a branch of its own, "Stock
examples <time>", and leaves it to look at in the pages. It needs Docker only: the examples are
a Go test, `server/internal/app/examples_test.go`, run in the Go image.

**The rush hour** of phase 6 (GOO-27): `./rushhour.sh 0911234567 <password>` gives this server a
year of service first (219,000 visits, made once, in about a minute), then a branch of its own,
"Rush hour <time>", with 40 tables, 6 waiters on a shift and a manager. Each table orders once a
minute: one order in two from a guest's phone, which the table's waiter confirms from their open
line, as the waiter app does, and the other by mouth. After ten orders the guest asks for the bill,
and the waiter takes it: two visits in five by a bank receipt the fake Goom Verify checks, the rest
in cash. Two guest phones per table and every staff phone keep their open line. It passes when 95%
of the answers arrive inside 300 ms, 99% inside 1 second, every event reaches the staff's lines
within 1 second, and no answer is unexpected (point 18, decided by Abreham on 2026-12-12). By
default it runs 5 minutes at 10 times the speed: an order every 6 seconds per table. The
real hour is `RUSH_MINUTES=60 RUSH_SPEED=1 ./rushhour.sh …`. It
is a Go test too, `server/internal/app/rushhour_test.go`, run in the Go image.

**The whole visit, before every demo** (GOO-50): `./e2e.sh 0911234567 <password>` runs one visit
end to end against this server, over HTTPS, in about 15 seconds (a minute on a server just set
up, while Goom Verify's banks come). The owner makes a branch of its own, "E2E <time>", with a
menu and a Telebirr account; its manager adds a waiter, two tables and an open shift; the waiter
signs in, ready for the shift; a guest at table 1 orders 2 large macchiatos and a tibs from the
sticker; the waiter's phone is buzzed, and the waiter confirms; the guest asks for the bill; a
printed receipt of 370 birr; 200 birr by Telebirr, checked by the fake Goom Verify, then 200 birr
cash, a 30 birr tip; the guest gives 5 stars and a thumb up for the tibs; the day's report shows
2 payments, 400 birr taken, balanced, and the waiter's table and stars. The buzz is checked in
the relay's log, "Table 1: new order" for that run's phone. It is a Go test,
`server/internal/app/visit_test.go`, run in the Go image; each run leaves its branch to look at.

`./e2e.sh 0911234567 <password> --app [DIR]` adds the waiter app's part: the app's own
connection (`HttpWaiterApi` of goomcafe-app, at `DIR`, by default next to this repository) signs
in as that waiter and serves table 2. The open line tells it of the guest's order and the bill;
it confirms, a Telebirr receipt is verified and the same one again refused, cash 5 birr over is
rounding, and the waiter's day counts both tables. It is a Flutter test,
[`app-e2e/`](app-e2e/), run with this machine's Flutter, which uses the app by path and writes
nothing in it.

## Trust its certificate

Caddy is its own certificate authority here (`local_certs` in the [Caddyfile](Caddyfile)), so a
browser warns until you trust its root, once per machine:

```
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt goomcafe-test-root.crt
```

- **Windows:** `certutil -addstore -user Root goomcafe-test-root.crt`
- **macOS:** open the file, add it to the login keychain, and set it to "Always Trust".
- **curl:** `--cacert goomcafe-test-root.crt` (on Windows also `--ssl-no-revoke`).

The root stays the same until the `caddy-data` volume is deleted (`down -v`).

## From a phone on the same Wi-Fi

The waiter app's dev build trusts only the phone's own certificates, not this Caddy's root, but it
may use plain HTTP (the app's `network_security_config_cleartext.xml`). So a phone takes the same
server over HTTP, on port 8088. In `.env`: `GOOMCAFE_TEST_HTTP_BIND=0.0.0.0`; then `docker compose
up -d --wait`. With this computer's address on the Wi-Fi, for example `192.168.1.20`:

```
flutter run --dart-define=DEV_SERVER_URL=http://192.168.1.20:8088
```

`curl http://192.168.1.20:8088/readyz` from another machine on the Wi-Fi says whether it is
reachable; if not, the computer's firewall must let port 8088 in. Plain HTTP is for fake data on
a Wi-Fi you trust: a waiter's sign-in crosses it unencrypted. Set `GOOMCAFE_TEST_HTTP_BIND` back
to `127.0.0.1` afterwards.

A browser on the phone can use HTTPS instead: `GOOMCAFE_TEST_BIND=0.0.0.0` and
`GOOMCAFE_TEST_HOST=192.168.1.20`, and the phone trusts the root above (Android: Settings →
Security → Encryption & credentials → Install a certificate → CA certificate).

## Buzzes to a locked phone

By default the relay logs each buzz and sends nothing. To have it send through Google (Firebase),
put the relay's Google key file somewhere outside the repository (Abreham has it), and in `.env`:

```
GOOMCAFE_TEST_GOOGLE_KEY_FILE=C:/keys/goom-cafe-relay.json
```

Then start with both files:

```
docker compose -f compose.yaml -f compose.google.yaml up -d --wait
```

The relay then knows only the test server's key, from this project's network. The phone must run
an app build with Firebase, and give its token after sign-in. `docker compose logs relay` shows
each buzz's status (202 sent, 410 a token Google does not know). The [relay's
README](../../relay/README.md#sending-to-a-real-phone-goo-39) says more. Without
`compose.google.yaml`, the next `up` goes back to logging.

## Every day

| | |
|---|---|
| After a pull | `docker compose up -d --build --wait` (new migrations run by themselves). If Compose says the network must be recreated, `docker compose down` first: the data stays |
| Logs | `docker compose logs -f server` |
| Stop | `docker compose down` (the data stays) |
| Start again from nothing | `docker compose down -v`, then "Start it" again |

## On a server later

The same files, with five changes: a real name in `GOOMCAFE_TEST_HOST` (for example
`test.goomcafe.et`); `GOOMCAFE_TEST_BIND=0.0.0.0` and `GOOMCAFE_TEST_HTTPS_PORT=443`; `local_certs`
removed from the Caddyfile, so that Caddy gets a public certificate by itself; and port 80 added to
`caddy`'s ports in `compose.yaml`, which the certificate needs. The plain HTTP site and its port
(8088) are taken out: with a public certificate the dev app uses HTTPS.
