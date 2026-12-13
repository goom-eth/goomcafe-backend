# A cafe's server

How a cafe's own server is installed, updated, backed up and restored: one server per cafe,
Ubuntu 24.04 LTS, with all its branches inside one database. [The test server](../test/README.md)
is something else: fake data, on a developer's machine.

| File | What it is |
|---|---|
| `package.sh` | Makes the package of one version, on a developer's machine |
| `goomcafe-install` | A new server becomes a running cafe, new or restored from its backups |
| `goomcafe-update` | A cafe's server moves to a new version, or stays on its own if the new one fails |
| `goomcafe-app` | Gives the waiters' phones a new waiter app, built for this cafe |
| `goomcafe-backup`, `goomcafe-backup.service`, `.timer` | The backup, every night, to our backup server |
| `compose.yaml`, `Caddyfile` | What runs: PostgreSQL 16 with pgBackRest, the migrations, the core, Caddy |
| `db/` | The database's image: PostgreSQL 16.14 (Debian's) and pgBackRest |
| `goomcafe-compose`, `goomcafe` | Two commands the install puts on the server |
| `lib.sh` | What the scripts share; it also says where everything is on the server |
| `test/` | The test of all of it on stand-in servers: `test/run.sh` |

**Nothing updates by itself.** A cafe's server changes version only when the cafe asks, and we
run `goomcafe-update`. There is no remote switch: the cafe keeps running whatever happens to us.

## The package

On a developer's machine with Docker, from the repository:

```
deploy/cafe/package.sh 0.18.0
```

It builds the core and the database's image, and writes `dist/goomcafe-0.18.0.tar.gz` (about
180 MB): the images of the core, the database and Caddy, and the files above. The cafe's server
pulls nothing from the internet but Docker itself. *(Signing it, and the pages and the waiter app
inside it, come with GOO-43.)*

Copy it to the server, and unpack it there:

```
scp dist/goomcafe-0.18.0.tar.gz root@SERVER:
ssh root@SERVER
tar xzf goomcafe-0.18.0.tar.gz && cd goomcafe-0.18.0
```

## Our backup server

One server of ours holds every cafe's backups, reached over SSH. **For each cafe, before its
install:**

1. Make the cafe's SSH key, on our side: `ssh-keygen -t ed25519 -N "" -C entoto.goomcafe.et -f entoto.key`.
2. On the backup server: a user for the cafe (such as `cafe-entoto`), with a shell, `rsync`
   installed, `entoto.key.pub` in its `~/.ssh/authorized_keys`, and a folder it owns, such as
   `/srv/backups/entoto.goomcafe.et`.
3. Note the backup server's host key fingerprints (`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`),
   to compare with the ones the install shows.

In the cafe's folder there, `db/` holds pgBackRest's backups and the write-ahead log, **encrypted**
with the cafe's passphrase (AES-256): our backup server cannot read them. `photos/` holds the menu's
photos, as they are: guests see them anyway.

## Installing

**Before:** the cafe rents a server with Ubuntu 24.04 LTS, at least 2 CPUs, 4 GB of memory and
40 GB of disk, and gives us root over SSH. Ports 22, 80 and 443 are open to the internet. The
cafe's name under `goomcafe.et` (such as `entoto.goomcafe.et`) points at its address. Its place
on the backup server is ready (above).

```
./goomcafe-install --cafe "Entoto Cafe" --host entoto.goomcafe.et \
    --owner "Abebe Kebede" --phone 0911234567 --calendar ethiopian --vat 15 \
    --goomverify-url https://… --goomverify-key-file gv.key \
    --buzz-url https://buzz.goomcafe.et --buzz-key-file buzz.key \
    --backup-server cafe-entoto@backup.goomcafe.et \
    --backup-path /srv/backups/entoto.goomcafe.et --backup-key-file entoto.key
```

In a few minutes:

1. **Docker**, from Docker's own repository, if the server has none.
2. **The clock** is kept right (NTP). The 30-minute and 2-hour rules and every report's day depend
   on it.
3. **`/opt/goomcafe/cafe.env`**: the cafe's address and new secrets (the database's password, the
   key that signs logins, the key that seals the stored keys, the backups' passphrase). Root only.
4. **The backup server**: its host keys are recorded and shown (compare them with the ones you
   noted), and the cafe's key is tried.
5. **The images** are loaded, and the database, the migrations, the core and Caddy start.
6. **The cafe and its owner** are set up. **The owner's password is shown once**: give it to the
   owner, who changes it at the handover.
7. **The keys**, if their files were given. They can be stored later too:
   `goomcafe keys set goomverify < gv.key`. Then delete the key files.
8. **HTTPS**: Caddy gets the certificate for the name, and the script checks that
   `https://NAME/readyz` answers. If the name does not point at the server yet, it says so, and
   the cafe works as soon as it does.
9. **The first backup** is made, and the nightly one switched on.
10. **The backups' passphrase is shown once**, at the very end. **Keep it in Goom's password
    manager, with the cafe's name**: without it, no backup can be read, and a lost server cannot
    be restored. (`--backup-passphrase-file` gives one instead of making it.)

If it stops half way, fix what it says and run it again with the same options: it keeps the
secrets it made, and does not set up the cafe twice. Once it has finished, it refuses to run again.

Without `--goomverify-url` there are no payment checks, and without `--buzz-url` no buzzes, until
they are added to `cafe.env` (`CAFE_GOOMVERIFY_URL`, `CAFE_BUZZ_URL`) and the server restarted:
`goomcafe-compose up -d`. `--no-backups` instead of the backup options is for a test server only.

## On the server

| | |
|---|---|
| What runs, and whether it is healthy | `goomcafe-compose ps` |
| The server's log | `goomcafe-compose logs -f server` (each container keeps at most 5 files of 20 MB) |
| The version | `goomcafe version` |
| The keys | `goomcafe keys status` |
| The sticker sheet of a branch, to print | `goomcafe stickers Bole > stickers.pdf`: six stickers to an A4 page; print at 100%. The branch's name may be left out when the cafe has one |
| Restart the server | `goomcafe-compose restart server` |
| Stop everything, and start it again | `goomcafe-compose stop`, then `goomcafe-compose up -d --wait` |
| A backup now | `goomcafe-backup` |
| The backups, and their log | `goomcafe-compose exec --user postgres db pgbackrest info`, `journalctl -u goomcafe-backup` |
| When the last backup finished | `cat /opt/goomcafe/backup/last-success` |
| The waiter app the phones are offered | `goomcafe-app` |

The data is in Docker volumes: `goomcafe_db-data` (the database), `goomcafe_server-data` (the
menu's photos, and the waiter app) and `goomcafe_caddy-data` (the certificates). Nothing here removes them.

## The waiter app

The waiter app is built once per cafe, with the cafe's address in it, so it is not in the package.
The app's `tool/build_cafe.ps1 -ServerUrl https://<this cafe's address> ...` writes a folder,
`dist/<address>/`: the APK, `latest.json` and `SHA256.txt`. Copy that folder to the server, then:

```
sudo goomcafe-app ./entoto.goomcafe.et
```

It refuses an app built for another address, a build not newer than the one offered, and an APK
that does not match `SHA256.txt`. It puts the APK, then `latest.json`, in the server's data, and
checks that `https://<address>/api/v1/app/latest` offers it and the APK downloads. The phones offer
the update by themselves; older APKs stay. The app is not in the nightly backup: after a restore,
run `goomcafe-app` again with the latest build.

The first install of the app on a phone is by hand (the APK from the same folder); after that the
phones update from the cafe's own server.

## Backups

- **All day:** each file of the database's write-ahead log goes to the backup server as soon as it
  is closed, and one is closed at least every 15 minutes. A lost server loses at most its last 15
  minutes.
- **Every night** at 03:30 in Addis Ababa (00:30 UTC), `goomcafe-backup` makes a full backup of the
  database, and adds the new photos to the backup server's copy. A night missed while the server was
  off is made up when it starts again.
- **Kept 14 days.** A full backup older than 14 days is removed, with the log it needed. Payer names
  are removed from the database after 30 days; with backups kept 14 days, a name is gone from every
  backup at most 44 days after it was written.

## Restoring, on a new server

When a cafe's server is lost (or moved), a new one becomes the same cafe, from its backups:

1. **Make sure the old server is off.** Two servers must never send to the same backups.
2. A new server, as for installing (above), with the cafe's name pointing at it. The same package
   version, or a newer one.
3. The cafe's SSH key to the backup server (the same one, or a new one put in place of it there)
   and **its backups' passphrase**, from Goom's password manager, in a file.
4. Then:

   ```
   ./goomcafe-install --restore --host entoto.goomcafe.et \
       --backup-server cafe-entoto@backup.goomcafe.et \
       --backup-path /srv/backups/entoto.goomcafe.et --backup-key-file entoto.key \
       --backup-passphrase-file entoto.passphrase
   ```

   It installs as above, but instead of a new cafe it brings back the database, from its latest
   full backup and then the write-ahead log up to the last file the old server sent, and then the
   photos. Everyone logs in as before, with the same passwords and PINs.
5. **The keys** (Goom Verify's and the buzz relay's) work only from the address they are registered
   for: move them to the new server's address, in Goom Verify's admin console and in the relay, and
   store them again here: `goomcafe keys set goomverify < gv.key`. Until then, `goomcafe keys
   status` says they do not open.
6. Delete the passphrase file. The new server's first backup is made, and its nightly backups go
   on, in the same place.

## Updating

Only when the cafe asks. Copy the new version's package to the server, unpack it, and from its
folder:

```
./goomcafe-update
```

It loads the new images, stops the server, copies the whole database to `/opt/goomcafe/backups/`,
and starts the new version, whose migrations run first. Then it checks that the server runs the new
version and answers over HTTPS.

**If anything fails**, it puts the old version back, and the database as it was before the update,
and starts it again: the cafe runs as before, with its data. It then ends with an error, and keeps
the new version's log in `/opt/goomcafe/backups/failed-VERSION-TIME.log`, to find out why.

Guests and waiters see the cafe stop for about a minute: do it when the cafe is closed or quiet.
Only the copy of the database from the latest update is kept, because an older one still holds
payer names that the server has removed since (the 30-day rule).

## The test

[`test/run.sh`](test/run.sh) runs on stand-ins for new servers (Ubuntu 24.04
with systemd and no Docker, as containers that run their own Docker) and for our backup server.
The first server is installed from an older version, with its backups; refuses a second install;
is updated to a version whose last migration fails (and stays on the old one with its data); and is
updated to this version, with two migrations. The waiter app is given to the phones, and another
cafe's app, the same build again and a damaged APK are refused. A photo is added and the nightly backup runs; a branch
is made after it; then the server is switched off. A second new server is restored from the backups
at another address: the branch made after the backup is there (from the write-ahead log), the
owner's password works, the photo is served, the key is stored again, and its own backups run. It
takes about ten minutes.
