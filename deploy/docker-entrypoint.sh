#!/bin/sh
set -eu

mkdir -p /data
chown -R manis:manis /data

exec su-exec manis /usr/local/bin/manis-server "$@"
