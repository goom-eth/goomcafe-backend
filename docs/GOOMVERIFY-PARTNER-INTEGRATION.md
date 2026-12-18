# Connecting Goom Verify to Goom Cafe: what the partner API must do

**For:** the Goom Verify developer.
**From:** the Goom Cafe backend team, 18 December 2026.

Goom Cafe is a cafe system: guests order from a QR sticker, waiters confirm on an Android app, and
a guest pays by bank transfer or wallet. The waiter then scans or types the receipt, and **Goom
Cafe asks Goom Verify whether the money really arrived** in the cafe's account. Every cafe runs its
own Goom Cafe server, and each of those servers calls Goom Verify.

Goom Cafe's side is built and tested against a fake of Goom Verify. This document says what the
real Goom Verify must offer for a cafe to switch the fake for it.

**The source of truth is [`contract/partner-v1.yaml`](../contract/partner-v1.yaml)** (OpenAPI 3.0,
version `1.0.0-draft.2`). This file explains it and adds what the YAML cannot say. Where the two
differ, tell us: the YAML is what our code follows.

---

## 1. What to build, in short

Three endpoints under one base address, `https://<goom-verify-host>/partner/v1`:

| Endpoint | What it does | How often one cafe calls it |
|---|---|---|
| `POST /check` | Check one receipt for one branch | Each time a waiter checks a payment: a few a minute at rush hour |
| `PUT /accounts` | Replace the cafe's list of bank accounts | When the owner changes the list, then once a minute until you accept it |
| `GET /banks` | Which banks are working, down or off | Once a minute, always |

Every call carries one cafe's **partner key** as `Authorization: Bearer <key>`.

**Version 1 never changes once it is released.** Our servers run in cafes and are updated only when
the cafe asks, so an old server may call you for months. A change that breaks v1 goes in
`/partner/v2`, beside it.

---

## 2. Partners, keys and addresses

- **One cafe is one partner, with one key.** You make the key in Goom Verify's admin console and
  show it once. We type it on the cafe's server (`goomcafe keys set goomverify`), where it is
  stored encrypted. It is never in a log, an answer or the apps.
- **The key works only from its cafe server's address.** Register the cafe server's public address
  with the key. A call from another address answers `403 address_not_allowed`; Goom Cafe treats
  that as a leaked key and raises an alert.
  - **IPv6:** if your host has an IPv6 address (AAAA record) and the cafe server has one too, the
    call comes **from the cafe's IPv6 address**, not its IPv4. Either let a key hold both
    addresses, or serve the partner API over IPv4 only.
  - **A cafe moves server** (after a lost server, for example): the new server has a new address.
    We need a way to change a key's address without making a new key. Tell us how: console, API or
    a message to you.
- **Switching a partner off** answers `403 checks_off` on every call. The waiters then take cash
  or "paid, not checked". This is the only remote switch we accept: nothing else in Goom Cafe can
  be turned off from outside.
- **A replaced or unknown key** answers `401 key_invalid`.

---

## 3. `POST /check`: one receipt

### The request

```json
{
  "branch_id": "3f8e2c1a-6b7d-4e9f-a0b1-c2d3e4f5a6b7",
  "from_bank": "telebirr",
  "to_bank": "cbe",
  "channel": "qr",
  "query_ref": "CK11ABC123",
  "scanned_at": "2026-12-10T09:15:00Z"
}
```

| Field | Meaning |
|---|---|
| `branch_id` | The Goom Cafe branch taking the payment. The money must have reached **this branch's accounts or the whole cafe's** (from `PUT /accounts`) |
| `from_bank` | The receipt's bank: where the payer paid **from**. The bank tile the waiter tapped, a `code` from `GET /banks`. Ask this bank |
| `to_bank` | Optional, "bank to bank": the bank of the cafe's account the money went **into**, when it is not `from_bank`. Without it, look through the branch's and the cafe's accounts, `from_bank`'s first |
| `channel` | `qr`, `photo` or `typed`: how the waiter gave the receipt. Not your own verify's `channel` |
| `query_ref` | What was scanned, read from a photo or typed, **as it was**, 1 to 512 characters. A CBE or CBE Birr QR link is sent whole |
| `scanned_at` | Optional. The first try of this receipt, when this is a retry. **The 2-hour rule counts from it.** Accept it only within the last 30 minutes |

Goom Cafe sends **no table, no bill, no amount and no guest**. Comparing the amount with the bill is
our job.

### The answer: always `200`, with a `result`

A receipt that pays nothing is still a good answer. Only a request that cannot be checked at all
is an error (section 6).

| `result` | When | Also send |
|---|---|---|
| `verified` | The money is in one of the branch's or the cafe's accounts | **Required:** `amount_cents` > 0, `reference`, `paid_at`, `received_into {bank, number}`. Also `from_bank`, `payer_name`, `source`, and `twin` or `null` |
| `not_found` | The bank has no such payment | — |
| `wrong_account` | The payment is real, but the money went elsewhere | `landed_bank`: when `to_bank` was sent and the money reached another of **this cafe's** banks; `null` when it went to someone else |
| `old_receipt` | Paid more than 2 hours before `scanned_at` (or now) | `paid_at` |
| `bank_slow` | The bank did not answer this time | — |
| `bank_down` | The bank is known to be down | — |
| `bank_off` | Goom Verify no longer checks `from_bank` (switched off, or retired) | — |
| `invalid` | The receipt cannot be checked as sent | `reason` (one of 8 codes) and `message` in plain words |

The `invalid` reasons, with your own verify's codes:

| `reason` | Your code |
|---|---|
| `wrong_shape` | `invalid_reference` |
| `unreadable` | `lookup_unavailable`, when retrying does not help |
| `other_banks_receipt` | `from_bank_mismatch` |
| `phone_needed` | `phone_needed` |
| `qr_needed` | `qr_needed`, `cbe_ft_not_found` |
| `pair_not_supported` | `pair_not_supported` |
| `time_unknown` | `payment_time_unknown` |
| `no_account` | `no_receiving_account` |

**Order of the checks:** a receipt that went to someone else is `wrong_account` before it is
`old_receipt`, as in your own verify.

**A `verified` answer missing any required field is treated as no answer at all.** The waiter
sees "try again". This is on purpose: a payment is never recorded on a half answer.

### Rules Goom Cafe depends on: please confirm each

1. **Answer within 20 seconds.** At 20 s Goom Cafe gives up and the waiter is told to try again. If
   the bank is slow, answer `bank_slow` yourself before then: it is a clearer screen for the waiter.
2. **Never answer "already used".** Goom Cafe keeps its own list of the receipts that paid a bill,
   across the whole cafe. The same real receipt checked twice must answer `verified` both times;
   we refuse the second.
3. **Refuse a receipt checked under the wrong bank.** Our "pays once" list is keyed by
   `from_bank` (the tile the waiter tapped) and your `reference`. If a waiter could check the same
   payment again under another tile and get `verified`, it would pay two bills. So when the
   reference belongs to another bank than `from_bank`, answer `invalid` / `other_banks_receipt`.
   **This is a security requirement, not a nicety.**
4. **Send the same `reference` for the same payment, every time.** Same case, no spaces, whatever
   form was scanned or typed (QR link, FT number, short number). Two forms of one payment that
   come back as two references would pay two bills.
5. **Send the `twin`.** When a payment has a number at a second bank (a CBE Birr payment into CBE
   also has CBE's FT number), send it as `twin {bank, reference}`. We lock both, so the payment
   cannot pay again through the other number.
6. **The 2-hour rule counts from `scanned_at`** when we send it. A waiter may retry a receipt for up
   to 30 minutes; its first try's time keeps the guest from being refused at minute 121.
7. **Times are UTC** (`paid_at`, `scanned_at`). A receipt printed without a zone is Ethiopia time,
   UTC+3. A day, for counting checks, is the Ethiopia day.

---

## 4. `PUT /accounts`: the cafe's bank accounts

```json
{
  "accounts": [
    { "branch_id": null, "bank": "cbe", "number": "1000123456789" },
    { "branch_id": "3f8e2c1a-6b7d-4e9f-a0b1-c2d3e4f5a6b7", "bank": "telebirr", "number": "0911234567" }
  ]
}
```

- **The list replaces the one before**, entirely. An empty list removes them all.
- `branch_id: null` is an account of the whole cafe. **At most one account per bank per branch, and
  one per bank for the whole cafe.** A branch's check counts the branch's accounts and the cafe's.
- At most 500 accounts; a number is 1 to 64 characters (an account number, or a wallet's phone
  number).
- **Answer `200`** with the list you now hold and `updated_at`. Log every change on your side.
- **Answer within 10 seconds.** Until you accept a list, the cafe server sends it again every
  minute, so the same list may arrive several times: treat a repeat as harmless.

---

## 5. `GET /banks`: which banks answer

```json
{
  "banks": [
    { "code": "cbe", "name": "CBE", "kind": "bank", "status": "working" },
    { "code": "dashen", "name": "Dashen Bank", "kind": "bank", "status": "down" }
  ],
  "checked_at": "2026-12-10T09:15:00Z"
}
```

- `kind` is `bank` or `wallet`; `status` is `working`, `down` (does not answer you now) or `off`
  (you no longer check its receipts; money **into** it from another bank still counts).
- Every cafe server calls it **once a minute**. Please make it cheap (a cached answer is fine) and
  answer within 10 seconds.
- **Bank codes are permanent.** The waiter app has a logo for each code, and the cafe's saved
  accounts use them. The codes we use today:

  | Code | Bank |
  |---|---|
  | `cbe` | Commercial Bank of Ethiopia |
  | `telebirr` | Telebirr |
  | `cbe_birr` | CBE Birr |
  | `abyssinia` | Bank of Abyssinia |
  | `dashen` | Dashen Bank |
  | `mpesa` | M-PESA |

  If your codes differ, tell us before anything is released: renaming a code later breaks saved
  accounts.

---

## 6. Errors, statuses and size

Errors are `{"error": {"code": "...", "message": "..."}}`; `validation_failed` adds `fields`.

| Status | `code` | Goom Cafe does |
|---|---|---|
| 401 | `key_invalid` | Tells the owner the key needs replacing |
| 403 | `checks_off` | Shows "checks are off": cash or "paid, not checked" |
| 403 | `address_not_allowed` | Refuses the check and raises an alert: the key may have leaked |
| 429 | `over_limit` | Shows "try again". **Send `Retry-After` in seconds**; without it we wait 60 s |
| 422 | `validation_failed` | Logged as a bug on our side |

How our client reads your answers:

- **Only 200, 401, 403, 422 and 429 are understood.** Any other status (500, 502, 503…), a
  timeout, or a refusal without `error.code` counts as "Goom Verify did not answer": the waiter
  sees "try again", and nothing is recorded. Never answer 200 for an internal error.
- **An unknown `result` value is treated as no answer.** Adding a result in v1 would turn all of
  its answers into "try again" on every cafe already installed: new results go in v2.
- **Answers above 256 KB are refused.** Keep them small; the bank list is the largest.
- Extra fields in your answers are ignored, but please keep to the contract.

---

## 7. Network and security

- **HTTPS only, with a certificate from a public authority.** In production the cafe server
  refuses to start with an `http://` address, so the key is never sent in clear. We use the system's
  certificate store; a self-signed certificate will not work.
- **Reachable from cafe servers in Ethiopia.** They are ordinary Ubuntu servers on the internet.
- **Data you send us:** `payer_name` is shown to the waiter and the owner and deleted from Goom
  Cafe after 30 days. Nothing else about the payer is kept. Please tell us what Goom Verify keeps of
  a partner's check, for both of our data protection notes.

---

## 8. Limits and load

| | Per cafe |
|---|---|
| `GET /banks` | 1 a minute, always |
| `PUT /accounts` | On each change, then 1 a minute until accepted |
| `POST /check` | Goom Cafe already limits each waiter: up to 6 in a row (after "try again"), then 4 a minute. A busy evening: about 1 to 3 a minute per branch; a cafe has 1 to a few branches |

The contract names your limits as "20 checks a minute per waiter, 300 per cafe". **Goom Cafe sends
no waiter**, so you cannot count per waiter: please confirm what you actually count (per key, per
branch?) and over what window. The YAML says "a minute" in one place and "an hour" in another;
please give us the real figures.

---

## 9. Testing it

1. **Our fake is the reference behaviour.** [`fake-goomverify/`](../fake-goomverify/README.md) is a
   small Go program that answers the whole partner API, with receipt numbers that trigger each
   result. Run it next to yours and compare answers for the same requests. Its own tests fail when
   it differs from `partner-v1.yaml`.
2. **Staging first.** Give us a staging address and a key. We point a test cafe at it
   (`GOOMCAFE_GOOMVERIFY_URL`), store the key, and run the waiter app's payment screens: every
   result, every refusal, the time limit and the accounts list.
3. **Then production, with a test cafe and real receipts.** Your staging has fake data only and runs
   abroad, where telebirr does not answer, so a real receipt can only be checked on production. Our
   plan has this as a gate before the first real cafe: **"a test cafe checks a real receipt against
   Goom Verify production"**.

### Done when

- [ ] `POST /check` answers every `result` and every `invalid` reason as in section 3, within 20 s
- [ ] A receipt checked under the wrong bank tile answers `invalid` / `other_banks_receipt`
- [ ] The same payment always comes back with the same `reference`, and with its `twin` when it has one
- [ ] `PUT /accounts` replaces the list, holds one account per bank per branch and per cafe, and answers `updated_at`
- [ ] `GET /banks` answers the codes in section 5, cheaply, within 10 s
- [ ] Keys: one per cafe, shown once, bound to the cafe server's address (IPv4 and IPv6), with a way to move it
- [ ] Refusals use the five codes and statuses of section 6, `over_limit` with `Retry-After`
- [ ] Served over HTTPS with a public certificate, at `/partner/v1`
- [ ] A test cafe checks a real receipt on production

---

## 10. What we need back from you

1. **The production and staging base addresses** (the part before `/partner/v1`).
2. **How a cafe gets its key**, and how its address is registered and changed.
3. **Who we contact** when a cafe raises `address_not_allowed`, or a key must be revoked at once.
4. **Your answers to the open points** in the contract's header:
   - Goom Verify's rules list a public API as rejected: that rule needs changing for partners with
     a key, and a line added to your data protection notes.
   - What Goom Verify keeps of a partner's check.
5. **The real rate limits** (section 8) and **your bank codes**, if they differ from section 5.
6. **Anything in `partner-v1.yaml` you cannot do as written**, before you build it. Once a cafe
   runs against v1, it cannot change.
