# Releasing the waiter app through Telegram

**The channel: [t.me/GoomCafe](https://t.me/GoomCafe).** Decided on 18 December 2026: the waiter
app is released only there for now. The servers hold no APK, so the app offers "Open in Telegram"
only, never "Download directly".

The waiter app checks for a newer build when it opens and when it comes back to the front (at
most every 10 minutes). It asks its cafe's server, `GET /api/v1/app/latest`. A newer build puts a
dot on the Settings tab and an **"Update available"** card there:

- **Open in Telegram** opens the post in the cafe's Telegram channel, where the waiter downloads
  and installs the APK.
- **Download directly** appears beside it when the cafe's server also holds the same APK.

The app follows only these two kinds of link: a post on `t.me` and the cafe's own server. The
server's answer is set by four settings (contract 0.30.0).

## Releasing a new build

1. **Raise the build number** in the app's `pubspec.yaml` (`version: 1.2.0+7`: the `7` is the build).
   The phones compare build numbers, never versions.
2. **Build and sign** the cafe's APK with `tool/build_cafe.ps1`, with the **release signing key**.
3. **Post the APK** in the cafe's Telegram channel, with the version and what is new in the
   caption.
4. **Copy the post's link.** In Telegram: right-click the post (or long-press), *Copy Post Link*.
   It looks like `https://t.me/GoomCafe/12`, or `https://t.me/c/1234567890/12` for a
   private channel.
5. **Set the four settings** on the cafe's server:

   | Setting | Example | Note |
   |---|---|---|
   | `GOOMCAFE_APP_VERSION` | `1.2.0` | What the waiter reads |
   | `GOOMCAFE_APP_BUILD` | `7` | **Must be the build of the APK you posted** |
   | `GOOMCAFE_APP_CHANNEL_URL` | `https://t.me/GoomCafe/12` | The post, not the channel |
   | `GOOMCAFE_APP_NOTES` | `Pay from the table` | Optional, at most 500 characters |

   - **On Railway:**
     ```
     railway variable set GOOMCAFE_APP_VERSION=1.2.0 GOOMCAFE_APP_BUILD=7 \
       GOOMCAFE_APP_CHANNEL_URL=https://t.me/GoomCafe/12 \
       "GOOMCAFE_APP_NOTES=Pay from the table" --service goomcafe-server
     ```
     Railway restarts the server with them.
   - **On a cafe's own server:** add `CAFE_APP_VERSION`, `CAFE_APP_BUILD`, `CAFE_APP_CHANNEL_URL`
     and `CAFE_APP_NOTES` to `/opt/goomcafe/cafe.env` (quote the notes:
     `CAFE_APP_NOTES="Pay from the table"`), then restart: `goomcafe-compose up -d server`.

   The server refuses to start when the settings are wrong: a link that is not a Telegram post, a
   build that is not a whole number, or the version, build and link not all set together. It says
   which one.
6. **Check it:**
   ```
   curl https://<the cafe's address>/api/v1/app/latest
   ```
   It must answer the new `version`, `build` and `channel_url`.
7. **Within 10 minutes** of opening the app, every waiter with an older build sees the update.

## If the server also holds the APK

A cafe server updated with `goomcafe-update` can hold the APK itself (`app/latest.json` in its data
folder). The server answers the **newer** of the two builds. If both have the **same** build, the
card shows both: Telegram first, and the direct download as the backup, for example while Telegram
is blocked. An older build is never offered.

## Keeping it safe

- **The signing key.** Android installs an update over the app only if it is signed with the same
  key. Keep the release key out of git and out of chat, with backups. A lost key means every waiter
  must uninstall and install again.
- **The channel's admins** must use Telegram's two-step verification. Anyone who takes over an
  admin account can post an APK to every waiter.
- **Waiters install only from the post the app opens,** never from an APK forwarded in a chat.
- **The first install** from Telegram asks the waiter to allow Telegram to install apps. It is
  asked once per phone.
