#!/bin/sh
set -eu

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
DATA_DIR="${MAILMCP_DATA_DIR:-/data}"

mkdir -p "$DATA_DIR"

if [ "$(id -u)" = "0" ]; then
  if [ "$PUID" = "0" ]; then
    exec /mailmcp "$@"
  fi
  chown -R "${PUID}:${PGID}" "$DATA_DIR"
  exec su-exec "${PUID}:${PGID}" /mailmcp "$@"
fi

exec /mailmcp "$@"
