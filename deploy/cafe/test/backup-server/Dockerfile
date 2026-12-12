# A stand-in for our backup server, for deploy/cafe/test/run.sh: SSH, with
# SFTP (for pgBackRest) and rsync (for the photos), and one user, "cafe",
# who logs in with a key only and owns /srv/backups.
FROM alpine:3.22

RUN apk add --no-cache openssh-server rsync \
 && ssh-keygen -A \
 && adduser -D -s /bin/sh cafe \
 && sed -i 's/^cafe:!/cafe:*/' /etc/shadow \
 && mkdir -p /srv/backups /home/cafe/.ssh \
 && chown cafe:cafe /srv/backups /home/cafe/.ssh \
 && chmod 700 /home/cafe/.ssh \
 && printf 'PasswordAuthentication no\nPermitRootLogin no\n' >> /etc/ssh/sshd_config

EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]
