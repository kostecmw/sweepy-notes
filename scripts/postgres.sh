# Sourced by the checks. Starts a temporary PostgreSQL of the version used by Compose, which is
# removed when the script exits, and sets SWEEPY_TEST_DATABASE_URL. Extra arguments go to PostgreSQL.
start_postgres() {
	image=$(sed -n 's/^ *image: *\(postgres:.*\)$/\1/p' compose.yaml)
	password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
	container=$(docker run --rm -d -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql/data \
		-e POSTGRES_PASSWORD="$password" "$image" "$@")
	trap 'docker rm -f -v "$container" >/dev/null 2>&1' EXIT
	trap 'exit 1' INT TERM

	i=0
	until docker exec "$container" pg_isready -q -h 127.0.0.1 -U postgres; do
		i=$((i + 1))
		[ "$i" -lt 60 ] || { docker logs "$container"; echo "PostgreSQL did not start" >&2; exit 1; }
		sleep 0.5
	done
	port=$(docker port "$container" 5432/tcp | sed 's/.*://')
	SWEEPY_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/postgres?sslmode=disable"
	export SWEEPY_TEST_DATABASE_URL
}
