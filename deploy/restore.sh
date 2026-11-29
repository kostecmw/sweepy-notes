#!/bin/sh
# Replaces the database with a backup made by backup.sh:
#   deploy/restore.sh file.dump --yes
#
# A backup may list notes that were issued later. They must never be issued again, so all
# notes that were available are closed in the same transaction that restores them, and all
# contents are removed before the service starts. Notes that nobody has read are lost.
set -eu
[ $# -eq 2 ] && [ "$2" = --yes ] || { echo "usage: $0 file.dump --yes" >&2; exit 2; }
dump=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
cd "$(dirname "$0")/.."
. deploy/lib.sh
[ -f "$dump" ] || fail "no such file: $dump"

docker compose up -d --wait db
# Everything that can be checked is checked while the service still works.
complete_dump "$dump" || fail "not a complete backup of Sweepy Notes"

# Stopped containers stay stopped even when the server restarts.
docker compose stop proxy-public proxy-internal app
trap 'echo "FAIL: not restored completely; the service stays stopped. Run this script again." >&2' EXIT
trap 'exit 1' INT TERM

# The script is written completely first: a pipe would hide an error of pg_restore.
docker compose exec -T db sh -euc '
	sql=$(mktemp)
	trap "rm -f $sql" EXIT
	{
		echo "DROP SCHEMA public CASCADE; CREATE SCHEMA public;"
		pg_restore --no-owner --no-privileges -f -
	} >"$sql"
	cat >>"$sql" <<-END
		UPDATE public.notes SET
			state = CASE WHEN expires_at <= clock_timestamp() THEN \$\$expired\$\$ ELSE \$\$closed\$\$ END,
			ended_at = least(expires_at, clock_timestamp())
		WHERE state = \$\$available\$\$;
	END
	psql -U sweepy -d sweepy -q -v ON_ERROR_STOP=1 --single-transaction -f "$sql" >/dev/null
' <"$dump"

# Applies missing migrations, closes whatever is left and removes all contents.
docker compose run --rm -T app close-all
left=$(docker compose exec -T db psql -U sweepy -d sweepy -qAtc "SELECT count(*) FROM notes WHERE state = 'available'")
[ "$left" = 0 ] || fail "$left notes are still available"
trap - EXIT
echo "Restored. All notes are closed and all contents are removed. The service is stopped; start it with:"
echo "  docker compose up -d"
