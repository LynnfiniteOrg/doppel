#!/bin/sh
set -eu
# Container bind mounts retain the host user's ownership. Give that numeric uid a passwd entry
# (Postgres initdb requires one), then drop privileges before starting doppel or the app.
uid="${DOPPEL_INTERNAL_UID:-1000}"
gid="${DOPPEL_INTERNAL_GID:-1000}"
case "$uid" in ''|*[!0-9]*|0) uid=1000 ;; esac
case "$gid" in ''|*[!0-9]*|0) gid=1000 ;; esac
for f in /etc/group /etc/passwd; do [ -z "$(tail -c1 "$f")" ] || echo >> "$f"; done
has_gid=0
while IFS=: read -r _ _ g _; do
  if [ "$g" = "$gid" ]; then has_gid=1; break; fi
done < /etc/group
if [ "$has_gid" = 0 ]; then
  printf 'doppel:x:%s:\n' "$gid" >> /etc/group
fi
has_uid=0
while IFS=: read -r _ _ u _ _ _ _; do
  if [ "$u" = "$uid" ]; then has_uid=1; break; fi
done < /etc/passwd
if [ "$has_uid" = 0 ]; then
  printf 'doppel:x:%s:%s::/tmp/doppel-home:/bin/sh\n' "$uid" "$gid" >> /etc/passwd
fi
export HOME=/tmp/doppel-home
if [ ! -d "$HOME" ]; then
  install -d -o "$uid" -g "$gid" -m 700 "$HOME"
fi
# The capture relay and isolated app share only a private Unix socket in this named volume.
if [ "${DOPPEL_INTERNAL_CAPTURE_VOLUME:-}" = 1 ]; then
  chown "$uid:$gid" /doppel-capture
  chmod 700 /doppel-capture
fi
exec gosu "$uid:$gid" /usr/local/bin/doppel "$@"
