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
{"token": "<the phone's FCM token, 1 to 4096 characters>", "text": "Table 7: new order"}
```

| Status | Meaning |
|---|---|
| 202 | Google took it |
| 400 | The body is not a buzz: unknown fields, or a token or text that is missing or too long (text: 200 characters) |
| 401 | No key, or a key the relay does not know |
| 403 | A known key, from an address that is not its cafe's server's |
| 410 | Google says the token is no longer a phone's: the app must give a new one |
| 502 | Google refused it or did not answer |

`GET /healthz` answers `ok`. `relay healthcheck` asks it, for Docker.

The relay keeps nothing of a buzz. Its log names the cafe and the status, never a
token or a key. The stand-in sender logs the text and a short fingerprint of the
token.

## Settings

| Variable | Default | What |
|---|---|---|
| `RELAY_ADDR` | `:8091` | Where it listens |
| `RELAY_SENDER` | `log` | `log`: the stand-in, which sends nothing. `fcm`: Google |
| `RELAY_GOOGLE_KEY_FILE` | none | For `fcm`: our Google project's service account key file (JSON), with the Firebase Cloud Messaging API enabled |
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

1. In our Google project, enable the Firebase Cloud Messaging API, and make a service
   account key with the role "Firebase Cloud Messaging API Admin".
2. Start the relay with `RELAY_SENDER=fcm`, `RELAY_GOOGLE_KEY_FILE`, and `RELAY_CAFES`
   naming the test server's key and address.
3. On the waiter app, log in, give the token (`PUT /api/v1/me/push-token`), lock the
   phone, and have a guest order at one of the waiter's tables.

FCM sends a notification titled "Goom Cafe" at high priority, which wakes a locked
Android phone. The app chooses how it sounds.
