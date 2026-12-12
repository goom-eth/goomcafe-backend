# A stand-in for a cafe's new server, for deploy/cafe/test/run.sh: Ubuntu
# 24.04 with systemd, as a rented server comes, and without Docker.
#
# goomcafe-install installs Docker on it from Docker's repository, as on a
# real server. To make the test quicker, Docker's packages are fetched here
# into apt's cache, and the repository is then removed again: the script
# still adds the repository and installs from it, but downloads only what
# changed since this image was built.
FROM ubuntu:24.04

ENV container=docker DEBIAN_FRONTEND=noninteractive
RUN rm -f /etc/apt/apt.conf.d/docker-clean \
 && apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv ca-certificates curl gnupg iproute2 \
 && install -m 0755 -d /etc/apt/keyrings \
 && curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc \
 && echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable" \
      > /etc/apt/sources.list.d/docker.list \
 && apt-get update \
 && apt-get install -y --download-only docker-ce docker-ce-cli containerd.io docker-compose-plugin \
 && rm /etc/apt/sources.list.d/docker.list /etc/apt/keyrings/docker.asc \
 && systemctl mask systemd-logind.service getty.target console-getty.service

# SSH and rsync, for the backups: a rented server has them, this image
# does not. goomcafe-install installs them from apt's cache.
RUN apt-get install -y --download-only openssh-client rsync

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
