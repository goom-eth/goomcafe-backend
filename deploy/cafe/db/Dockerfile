# The cafe's database: PostgreSQL 16 with pgBackRest, which sends its
# backups and its write-ahead log to our backup server, over SFTP,
# encrypted. compose.yaml gives pgBackRest its settings (PGBACKREST_*);
# goomcafe-backup runs the nightly backup.
#
# pgBackRest comes from the PostgreSQL project's own repository, which
# this image already uses. The package holds this image, built once:
# nothing is installed on the cafe's server.
FROM postgres:16.14-bookworm

RUN apt-get update \
 && apt-get install -y --no-install-recommends pgbackrest \
 && rm -rf /var/lib/apt/lists/* \
 && pgbackrest version
