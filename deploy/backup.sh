#!/bin/sh
# Saves the metadata of the notes, never the contents, to a directory outside the project:
#   deploy/backup.sh /var/backups/sweepy [days]
# Backups older than the given number of days, 7 by default, are removed.
set -eu
umask 077
[ $# -ge 1 ] || { echo "usage: $0 directory [days]" >&2; exit 2; }
mkdir -p "$1"
dir=$(cd "$1" && pwd)
days=${2:-7}
cd "$(dirname "$0")/.."
. deploy/lib.sh

file=$dir/sweepy-$(date -u +%Y%m%dT%H%M%SZ).dump
trap 'rm -f "$file.part"' EXIT
trap 'exit 1' INT TERM
docker compose exec -T db pg_dump -U sweepy -d sweepy -Fc >"$file.part"
# A dump that cannot be read is not a backup.
complete_dump "$file.part" || fail "the dump is incomplete"
sync "$file.part"
mv "$file.part" "$file"
find "$dir" -maxdepth 1 -type f -name 'sweepy-*.dump' -mtime "+$((days - 1))" ! -path "$file" -delete
find "$dir" -maxdepth 1 -type f -name 'sweepy-*.dump.part' -mtime +0 -delete
echo "$file"
