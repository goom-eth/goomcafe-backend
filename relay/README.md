# The buzz relay

The relay takes a buzz from a cafe's Goom Cafe server and hands it to Google
(Firebase Cloud Messaging), which wakes the waiter's locked phone. It holds our
Google project's key, so that no cafe's server needs it. Its own Go module, with
no dependencies: the server never imports it.

```
cd relay
go test ./...
go run ./cmd/relay            # listens on :8091, with the stand-in sender
```

With nothing set, it serves one **development cafe** whose key is public
(`dev-buzz-key-for-this-machine-only`, the one in `server/.env.example`). That
key works only from this machine and private networks. The stand-in sender logs
each buzz and sends nothing.

## The API

`POST /v1/buzzes`, with the cafe's key as `Authorization: Bearer <key>`:

```json
{"token": "<the phone's FCM token, 1 to 4096 characters>", "text": "Table 7: new order",
 "data": {"event_id": "1042", "kind": "new_order", "table_id": "<uuid>", "table_name": "T7", "count": "1"}}
```

`data` is optional (GOO-39, 13 Dec 2026). With it, Google sends a **data message**: no
notification, the pairs as they are plus `"text"`, at high priority. The waiter app shows the buzz
itself, in the waiter's language and with its own sound, once even when its open line brought the
same event, and a tap opens the table. Without it, Google sends a **notification** titled "Goom
Cafe" with the text, as cafe servers did before data. The pairs: at most 8, keys of lower-case
letters, digits and `_` (not `from`, `notification`, `message_type`, `collapse_key`, `text`, or
starting with `google` or `gcm`), values of 1 to 200 characters, strings only. The cafe's server
sends what [its worker](../server/internal/buzz/worker.go) (`Data`) describes.

**Deploy the relay first.** An older relay refuses a buzz with `data` (400: unknown field).

| Status | Meaning |
|---|---|
| 202 | Google took it |
| 400 | The body is not a buzz: unknown fields, a token or text that is missing or too long (text: 200 characters), or data that breaks the rules above |
| 401 | No key, or a key the relay does not know |
| 403 | A known key, from an address that is not its cafe's server's |
| 410 | Google says the token is no longer a phone's: the app must give a new one |
| 502 | Google refused it or did not answer |

`GET /healthz` answers `ok`. `relay healthcheck` asks it, for Docker.

The relay keeps nothing of a buzz. Its log names the cafe and the status, never a
token or a key. The stand-in sender logs the text, the data and a short fingerprint of
the token.

## Settings

| Variable | Default | What |
|---|---|---|
| `RELAY_ADDR` | `:8091` | Where it listens |
| `RELAY_SENDER` | `log` | `log`: the stand-in, which sends nothing. `fcm`: Google |
| `RELAY_GOOGLE_KEY_FILE` | none | For `fcm`: our Google project's service account key file (JSON), with the Firebase Cloud Messaging API enabled |
| `RELAY_GOOGLE_KEY` | none | For `fcm`, instead of the file: its contents, where a host gives settings and not files (Railway). Set one of the two, never both |
| `RELAY_CAFES` | the development cafe | The cafes, as JSON (below). **Required with `fcm`** |
| `RELAY_TRUSTED_PROXY` | none | A proxy in front of the relay, believed when it names the client in `X-Real-IP`: `172.29.68.10/32,...` |

```json
[{"name": "entoto", "key_sha256": "<64 hex digits>", "from": ["203.0.113.5/32"]}]
```

- **A cafe's key** is at least 32 random characters (`openssl rand -base64 48`). It is
  stored on the cafe's server with `goomcafe keys set buzz`, sealed.
- **The relay keeps only its SHA-256**: `printf %s "$KEY" | sha256sum`.
- **`from`** is the cafe's server's public addresses. The key works from nowhere else.

## Sending to a real phone (GOO-39)

**Google's side is set up.** The Firebase project is `goom-cafe` (on the company's Google
account), with the Firebase Cloud Messaging API (V1) enabled and both Android apps registered:
`et.goomcafe.app` and `et.goomcafe.app.dev`. The relay's key belongs to the service account
`goom-cafe-relay@goom-cafe.iam.gserviceaccount.com`, whose only role is "Firebase Cloud
Messaging API Admin". The key file is kept off git and out of chat; whoever runs the relay gets
it from Abreham. If it leaks, delete that key in Google Cloud (IAM → Service accounts →
goom-cafe-relay → Keys) and make a new one.

**Check the key against Google**, with no phone:

```
cd relay
RELAY_TEST_GOOGLE_KEY_FILE=/path/to/key.json go test -run TestGoogleForReal -v ./buzzrelay
```

It gets an access token and sends to a made-up token, which Google must refuse as no phone's.
With `RELAY_TEST_PHONE_TOKEN` set to a real phone's token it also buzzes that phone. Without
the key file the test is skipped.

**On the test server**, the relay sends through Google with `compose.google.yaml`
([deploy/test](../deploy/test/README.md#buzzes-to-a-locked-phone)). Then, on the waiter app: log
in, so that the app gives its token (`PUT /api/v1/me/push-token`); lock the phone; have a guest
order at one of the waiter's tables.

FCM sends a data message at high priority, which wakes a locked Android phone, and the app shows
the buzz (see the API above); a buzz without data is a notification titled "Goom Cafe". The app
chooses how it sounds. Phones without Google Play services (Huawei) get no push: they
see buzzes only while the app is open.

**A dead token.** Google answers 404 or `UNREGISTERED` for a token no phone has any more (the
app was removed, or its data cleared), and 400 naming the registration token for one that was
never a phone's. The relay answers 410 to all three. The server then drops that token from the
waiter's phone, logs it, and sends that waiter nothing more until the app gives a new token, which
it does at its next sign-in. Any other 400 is the relay's own mistake: it answers 502, and the
token is kept.

**On Linux**, the key file must be readable by the relay's user (the image runs as nonroot,
65532): `chmod 0444` on a file only root can reach, or a Docker secret.
