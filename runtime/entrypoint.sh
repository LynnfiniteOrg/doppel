#!/bin/sh
set -eu
# Container bind mounts retain the host user's ownership. Give that numeric uid a passwd entry
# (Postgres initdb requires one), then drop privileges before starting doppel or the app.
uid="${DOPPEL_INTERNAL_UID:-1000}"
gid="${DOPPEL_INTERNAL_GID:-1000}"
if [ "$uid" = 0 ]; then uid=1000; fi
if [ "$gid" = 0 ]; then gid=1000; fi
if ! getent group "$gid" >/dev/null; then groupadd -K GID_MIN=1 -g "$gid" doppel; fi
if ! getent passwd "$uid" >/dev/null; then useradd -K UID_MIN=1 -K GID_MIN=1 -M -u "$uid" -g "$gid" -d /tmp/doppel-home doppel; fi
export HOME=/tmp/doppel-home
mkdir -p "$HOME"
chown "$uid:$gid" "$HOME"
# The capture relay and isolated app share only a private Unix socket in this named volume.
if [ "${DOPPEL_INTERNAL_CAPTURE_VOLUME:-}" = 1 ]; then
  chown "$uid:$gid" /doppel-capture
  chmod 700 /doppel-capture
fi
exec gosu "$uid:$gid" /usr/local/bin/doppel "$@"
