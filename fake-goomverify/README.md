# The fake Goom Verify

A fake of Goom Verify's partner API ([`contract/partner-v1.yaml`](../contract/partner-v1.yaml)), so
that nobody needs a real bank receipt to build or test Goom Cafe. Every answer can be triggered by
the receipt's number, or switched on from a test.

It is its own Go module, with nothing but Go's standard library, so the server never carries it.

## Run it

```
cd fake-goomverify
go run ./cmd/fake-goomverify                     listens on :8090
```

Or as an image: `docker build -t fake-goomverify .`, then
`docker run --rm -p 127.0.0.1:8090:8090 fake-goomverify`.

| Setting | Default | For |
|---|---|---|
| `FAKEGV_ADDR` | `:8090` | Where it listens |
| `FAKEGV_KEY` | `fake-partner-key` | The partner key it accepts, as `Authorization: Bearer <key>` |

## The test receipts

The same receipts as the waiter app's demo server and the test scenarios (GOO-130, in the app's
`docs/GOOM-CAFE-TEST-SCENARIOS-2026-12-09.md`), so a test written once runs on all of them.

| Number | Answer |
|---|---|
| Any other of 6 to 32 letters and digits, for example `FT24ABC123` | `verified`, 100.00 |
| With an ending `-N`, for example `FT24ABC123-860` | `verified`, N birr (here 860.00) |
| Starts with `NF` | `not_found` |
| Starts with `WA` | `wrong_account`, someone else's account (`landed_bank` null) |
| Starts with `OB` | `wrong_account`, landed in the branch's account at another bank (`landed_bank`); asked again as "Bank to bank" (`to_bank`), `verified` |
| Starts with `OLD` | `old_receipt`, paid 3 hours ago |
| Starts with `TRY` | `bank_slow` |
| Starts with `BAD`, or not the shape above | `invalid`, reason `wrong_shape` |
| Any, from a bank that is switched down | `bank_down` |
| Any, from a bank that is switched off | `bank_off` |

**It never answers "already used"**, and neither does the real partner API: Goom Cafe keeps its own
list of the receipts that paid a bill. The same receipt is `verified` every time.

As in Goom Verify, `from_bank` is the receipt's bank: where the payer paid from. A verified payment
names the account it reached, from the last `PUT /partner/v1/accounts`: the one at `to_bank` when
the waiter named it, else at `from_bank`, else the first in Goom Verify's order (CBE, Telebirr, CBE
Birr, Abyssinia, Dashen, M-PESA); the branch's before the cafe's. With no such account, the answer
is `invalid`, reason `no_account`.

- An Abyssinia QR is taken alone (`source: abyssinia_qr`) only for money into another bank of the
  cafe; into the cafe's Abyssinia account the bank is asked (`source: bank`).
- CBE Birr money into CBE has a `twin`: CBE's number, `FT` and the reference.

The banks are Goom Verify's six, with its names: no Awash.

## The switches

For tests. They need no key, and they are not part of the partner API: never expose the fake
outside a test machine.

| Call | Does |
|---|---|
| `PUT /_fake/next` `{"results": ["bank_slow", "verified"]}` | The next checks answer these, in order, whatever the number |
| `PUT /_fake/refuse` `{"code": "checks_off"}` | Every partner call is refused so: `key_invalid` 401, `checks_off` 403, `address_not_allowed` 403, `over_limit` 429 with `Retry-After`. `""` stops it |
| `PUT /_fake/banks/dashen` `{"down": true}` | The bank is down: `GET /banks` says so, and a check of its receipts answers `bank_down` |
| `PUT /_fake/banks/mpesa` `{"off": true}` | Goom Verify no longer checks the bank: `GET /banks` says `off`, and a check of its receipts answers `bank_off` |
| `PUT /_fake/delay` `{"ms": 3000}` | Every partner answer waits this long, to test the core's time limit |
| `GET /_fake/checks` | Every check received, oldest first, to test what the core sent |
| `GET /_fake/accounts` | The accounts last sent |
| `POST /_fake/reset` | Everything back as it started |

## Tests

`go test ./...` triggers every answer, both ways. It also reads `contract/partner-v1.yaml` and
fails when the fake and the contract differ: an endpoint, a result or a refusal.
