#!/bin/sh
# Starts the Compose project under a separate name, checks both listeners and removes it.
set -eu
cd "$(dirname "$0")/.."

POSTGRES_PASSWORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
export POSTGRES_PASSWORD
export PUBLIC_BASE_URL=http://sweepy.localhost:8080
export CREATE_BASE_URL=http://create.sweepy.localhost:8081
# Not the network of the normal project, which may still exist.
export FRONT_SUBNET=172.31.92.0/29
export FRONT_GATEWAY=172.31.92.1
export CREATE_ALLOWED_NETWORKS=
export TRUSTED_PROXIES=

compose() { docker compose --env-file /dev/null -p sweepy-smoke "$@"; }
cleanup() {
	code=$?
	if [ "$code" -ne 0 ]; then compose logs --tail 30 || true; fi
	rm -rf "$tmp"
	compose down -v --remove-orphans >/dev/null 2>&1 || true
	docker image rm sweepy-smoke-app >/dev/null 2>&1 || true
	exit "$code"
}
tmp=
trap cleanup EXIT
trap 'exit 1' INT TERM

fail() { echo "FAIL: $1" >&2; exit 1; }
status() { curl -s -o "${out:-/dev/null}" -m 10 -w '%{http_code}' "$@" || true; }
expect() {
	want=$1; name=$2; shift 2
	got=$(status "$@")
	[ "$got" = "$want" ] || fail "$name: got $got, want $want"
	echo "ok: $name ($got)"
}

wait_ready() {
	i=0
	until [ "$(status http://sweepy.localhost:8080/healthz)" = 200 ]; do
		i=$((i + 1)); [ "$i" -lt 30 ] || fail "service did not start"
		sleep 1
	done
}
b64u() { base64 -w0 | tr '+/' '-_' | tr -d '='; }
b64u_hash() { printf '%s' "$1" | tr -- '-_' '+/' | sed 's/$/=/' | base64 -d | openssl dgst -sha256 -binary | b64u; }
# put and post leave the response body in $tmp/out.
put() {
	out=$tmp/out status -X PUT --data-binary "@$tmp/container" -H 'Content-Type: application/octet-stream' \
		-H "Sweepy-Read-Hash: $(b64u_hash "$read_token")" -H "Sweepy-Manage-Hash: $(b64u_hash "$manage_token")" \
		-H 'Sweepy-TTL: 300' "$@"
}
post() { out=$tmp/out status -X POST -H "Authorization: Bearer $2" "$public/api/notes/$id/$1"; }
check() {
	[ "$2" = "$3" ] || fail "$1: got $2, want $3"
	echo "ok: $1 ($2)"
}
public=http://sweepy.localhost:8080
create=http://create.sweepy.localhost:8081
tmp=$(mktemp -d)
new_note() {
	id=$(head -c16 /dev/urandom | b64u)
	read_token=$(head -c32 /dev/urandom | b64u)
	manage_token=$(head -c32 /dev/urandom | b64u)
	{ printf 'SWPY\001'; head -c 100000 /dev/urandom; } >"$tmp/container"
}

compose up -d --build --wait
wait_ready

# Without configuration nobody can create notes.
expect 403 "create page without allowed networks" "$create/"
new_note
check "creation without allowed networks" "$(put -H "Origin: $create" "$create/api/notes/$id")" 403

export CREATE_ALLOWED_NETWORKS=$FRONT_GATEWAY
compose up -d --wait
wait_ready

for ip in 127.0.0.1 '[::1]'; do
	expect 200 "public page on $ip" --resolve "sweepy.localhost:8080:$ip" http://sweepy.localhost:8080/
	expect 200 "create page on $ip" --resolve "create.sweepy.localhost:8081:$ip" http://create.sweepy.localhost:8081/
done
curl -s http://sweepy.localhost:8080/ | grep -q 'id="view-read"' || fail "wrong page on the public listener"
curl -s http://create.sweepy.localhost:8081/ | grep -q 'id="view-form"' || fail "wrong page on the create listener"
echo "ok: each listener serves its own page"
for file in app.js style.css icon.svg; do
	expect 200 "$file of the public page" "http://sweepy.localhost:8080/$file"
done
for file in create.js style.css icon.svg; do
	expect 200 "$file of the create page" "http://create.sweepy.localhost:8081/$file"
done
expect 404 "the create script on the public listener" http://sweepy.localhost:8080/create.js
expect 200 "health on the internal listener" http://127.0.0.1:8081/healthz

check "creation on the public listener" "$(put -H "Origin: $create" "$public/api/notes/$id")" 404
check "creation from another site" "$(put -H 'Origin: https://evil.example' "$create/api/notes/$id")" 403
check "creation through another name" "$(put -H "Origin: $create" "http://localhost:8081/api/notes/$id")" 403
check "X-Forwarded-For of an untrusted peer is ignored" \
	"$(put -H "Origin: $create" -H 'X-Forwarded-For: 192.0.2.1' "$create/api/notes/$id")" 201
secrets="$read_token $manage_token $(b64u_hash "$read_token") $(b64u_hash "$manage_token")"
check "repeated creation" "$(put -H "Origin: $create" "$create/api/notes/$id")" 200
check "note page" "$(status "$public/n/$id")" 200
check "status" "$(post status "$manage_token")" 200
check "read with the manage token" "$(post read "$manage_token")" 404
check "read" "$(post read "$read_token")" 200
cmp -s "$tmp/out" "$tmp/container" || fail "content differs"
echo "ok: content is intact"
check "second read" "$(post read "$read_token")" 410
grep -q '"state":"issued"' "$tmp/out" || fail "wrong state"
new_note
check "creation over IPv6 loopback" \
	"$(put --resolve 'create.sweepy.localhost:8081:[::1]' -H "Origin: $create" "$create/api/notes/$id")" 201
check "revocation" "$(post revoke "$manage_token")" 200
check "read of a revoked note" "$(post read "$read_token")" 410
secrets="$secrets $read_token $manage_token"
# A container in the same network is another address than the gateway.
got=$(docker run --rm --network sweepy-smoke_front "$(sed -n 's/^ *image: *\(postgres:.*\)$/\1/p' compose.yaml)" \
	wget -S -O /dev/null --header 'Host: create.sweepy.localhost:8081' http://app:8081/api/config 2>&1 | sed -n 's/^ *HTTP[^ ]* \([0-9]*\).*/\1/p')
check "creation from another container" "$got" 403

compose logs --no-log-prefix >"$tmp/logs" 2>&1
grep -q '"route":"POST /api/notes/{id}/read"' "$tmp/logs" || fail "requests are not logged"
for secret in $secrets Bearer; do
	if grep -qF -e "$secret" "$tmp/logs"; then fail "a secret is in the logs"; fi
done
echo "ok: no secrets in the logs"

for port in 8080 8081; do
	for addr in $(docker compose --env-file /dev/null -p sweepy-smoke ps --format '{{range .Publishers}}{{.URL}}:{{.PublishedPort}} {{end}}' app); do
		case $addr in
		127.0.0.1:* | ::1:* | '[::1]:'* | :0) ;;
		*) fail "port published outside loopback: $addr" ;;
		esac
	done
	for ip in $(hostname -I 2>/dev/null || true); do
		case $ip in *:*) continue ;; esac
		got=$(status "http://$ip:$port/")
		[ "$got" = 000 ] || fail "port $port answers on $ip"
	done
done
echo "ok: ports are reachable on loopback only"

version=$(compose exec -T db psql -U sweepy -d sweepy -qAtc 'SELECT max(version) FROM schema_migrations')
[ "$version" -ge 1 ] || fail "migrations are not applied"
echo "ok: schema version $version"

compose exec -T app /sweepy status | grep -q '"running":true.*"problems":\[\]' || fail "status reports problems"
echo "ok: status reports no problems"

if compose run --rm -T app close-all >/dev/null 2>&1; then fail "close-all ran next to the service"; fi
echo "ok: close-all is refused while the service runs"

compose stop app >/dev/null 2>&1
code=$(docker inspect -f '{{.State.ExitCode}}' "$(compose ps -aq app)")
[ "$code" = 0 ] || fail "exit code after SIGTERM: $code"
echo "ok: graceful stop"

compose run --rm -T app close-all >/dev/null 2>&1 || fail "close-all failed with the service stopped"
echo "ok: close-all works with the service stopped"

echo "== Without the VPN: CREATE_ACCESS=public"
export CREATE_ACCESS=public CREATE_BASE_URL=
compose up -d --wait app >/dev/null 2>&1
wait_ready
out=$tmp/out expect 200 "the landing page on the public listener" "$public/"
grep -q 'id="view-landing"' "$tmp/out" || fail "no landing page"
expect 200 "the create script on the public listener" "$public/create.js"
expect 200 "settings on the public listener" "$public/api/config"
expect 000 "the create listener is closed" "$create/"
new_note
check "creation from another site" "$(put -H 'Origin: https://evil.example' "$public/api/notes/$id")" 403
check "creation without allowed networks" "$(put -H "Origin: $public" "$public/api/notes/$id")" 201
check "read" "$(post read "$read_token")" 200
cmp -s "$tmp/out" "$tmp/container" || fail "content differs"
check "second read" "$(post read "$read_token")" 410
