# A cafe's server

How a cafe's own server is installed and updated: one server per cafe, Ubuntu 24.04 LTS, with
all its branches inside one database. [The test server](../test/README.md) is something else:
fake data, on a developer's machine.

| File | What it is |
|---|---|
| `package.sh` | Makes the package of one version, on a developer's machine |
| `goomcafe-install` | A new server becomes a running cafe |
| `goomcafe-update` | A cafe's server moves to a new version, or stays on its own if the new one fails |
| `compose.yaml`, `Caddyfile` | What runs: PostgreSQL 16, the migrations, the core, Caddy |
| `goomcafe-compose`, `goomcafe` | The two commands the install puts on the server |
| `lib.sh` | What the two scripts share; it also says where everything is on the server |
| `test/` | The test of all of it on a stand-in server, run by `ci/check.sh install` |

**Nothing updates by itself.** A cafe's server changes version only when the cafe asks, and we
run `goomcafe-update`. There is no remote switch: the cafe keeps running whatever happens to us.

## The package

On a developer's machine with Docker, from the repository:

```
deploy/cafe/package.sh 0.18.0
```

It builds the core and writes `dist/goomcafe-0.18.0.tar.gz` (about 180 MB): the images of the core,
PostgreSQL and Caddy, and the files above. The cafe's server pulls nothing from the internet but
Docker itself. *(Signing it, and the pages and the waiter app inside it, come with GOO-43.)*

Copy it to the server, and unpack it there:

```
scp dist/goomcafe-0.18.0.tar.gz root@SERVER:
ssh root@SERVER
tar xzf goomcafe-0.18.0.tar.gz && cd goomcafe-0.18.0
```

## Installing

**Before:** the cafe rents a server with Ubuntu 24.04 LTS, at least 2 CPUs, 4 GB of memory and
40 GB of disk, and gives us root over SSH. Ports 22, 80 and 443 are open to the internet. The
cafe's name under `goomcafe.et` (such as `entoto.goomcafe.et`) points at its address.

```
./goomcafe-install --cafe "Entoto Cafe" --host entoto.goomcafe.et \
    --owner "Abebe Kebede" --phone 0911234567 --calendar ethiopian --vat 15 \
    --goomverify-url https://… --goomverify-key-file gv.key \
    --buzz-url https://buzz.goomcafe.et --buzz-key-file buzz.key
```

In a few minutes:

1. **Docker**, from Docker's own repository, if the server has none.
2. **The clock** is kept right (NTP). The 30-minute and 2-hour rules and every report's day depend
   on it.
3. **`/opt/goomcafe/cafe.env`**: the cafe's address and new secrets (the database's password, the
   key that signs logins, the key that seals the stored keys). Root only. It is never printed, and
   leaves the server only in its backup.
4. **The images** are loaded, and the database, the migrations, the core and Caddy start.
5. **The cafe and its owner** are set up. **The owner's password is shown once**: give it to the
   owner, who changes it at the handover.
6. **The keys**, if their files were given. They can be stored later too:
   `goomcafe keys set goomverify < gv.key`. Then delete the key files.
7. **HTTPS**: Caddy gets the certificate for the name, and the script checks that
   `https://NAME/readyz` answers. If the name does not point at the server yet, it says so, and
   the cafe works as soon as it does.

If it stops half way, fix what it says and run it again with the same options: it keeps the
secrets it made, and does not set up the cafe twice. Once it has finished, it refuses to run again.

Without `--goomverify-url` there are no payment checks, and without `--buzz-url` no buzzes, until
they are added to `cafe.env` (`CAFE_GOOMVERIFY_URL`, `CAFE_BUZZ_URL`) and the server restarted:
`goomcafe-compose up -d`.

## On the server

| | |
|---|---|
| What runs, and whether it is healthy | `goomcafe-compose ps` |
| The server's log | `goomcafe-compose logs -f server` (each container keeps at most 5 files of 20 MB) |
| The version | `goomcafe version` |
| The keys | `goomcafe keys status` |
| Restart the server | `goomcafe-compose restart server` |
| Stop everything, and start it again | `goomcafe-compose stop`, then `goomcafe-compose up -d --wait` |

The data is in Docker volumes: `goomcafe_db-data` (the database), `goomcafe_server-data` (the
menu's photos) and `goomcafe_caddy-data` (the certificates). Nothing here removes them.
*(Backups, to our backup server over SSH, come with GOO-20.)*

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

`ci/check.sh install` runs [`test/run.sh`](test/run.sh). A stand-in for a new server (Ubuntu 24.04
with systemd, and no Docker, as a container that runs its own Docker) is installed from an older
version, refuses a second install, is updated to a version whose last migration fails (and stays on
the old one with its data), and is then updated to this version, with two migrations. It takes about
ten minutes, most of it making the three packages.
