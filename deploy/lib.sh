# shellcheck shell=sh
# Sourced by the scripts that run on the server, after "cd" to the root of the project.
fail() { echo "FAIL: $1" >&2; exit 1; }
[ -f .env ] || fail ".env not found: see docs/deployment.md"
# The value of a variable in .env, without running the file as a script.
setting() { sed -n "s/^$1=//p" .env | tail -n 1; }
# Reads the whole dump, not just its table of contents.
complete_dump() {
	docker compose exec -T db pg_restore --list <"$1" 2>/dev/null | grep -q 'TABLE DATA public notes ' &&
		docker compose exec -T db pg_restore -f /dev/null <"$1" 2>/dev/null
}
