#!/bin/sh
# Deploys Sweepy Notes as docs/deployment.md describes on a stand and checks it from all sides.
#
# The server is a privileged container with its own Docker and two interfaces: the internet,
# IPv4 and IPv6, and the VPN. One client is in the internet, others are in the VPN. The stand is
# removed afterwards; KEEP=1 leaves it. SLOW=1 adds deliveries to slow clients (half an hour).
# Most of it checks CREATE_ACCESS=network with certificates from files. The last part switches to
# CREATE_ACCESS=public with a certificate from ACME: Pebble, the test CA of Let's Encrypt.
set -eu
cd "$(dirname "$0")/.."

wan=172.31.93 wan6=fd5e:9ee9:93: vpn=172.31.94
server=sweepy-stand-server
names="$server sweepy-stand-outside sweepy-stand-inside sweepy-stand-guest sweepy-stand-acme"
pebble_image=ghcr.io/letsencrypt/pebble:latest@sha256:0c81f05db371f436c97fb894bd6d2ab8fc9c8e2ce40f8bef8a8e15941bcd75ef
tmp=$(mktemp -d)
remove() {
	# shellcheck disable=SC2086
	docker rm -f -v $names >/dev/null 2>&1 || true
	docker network rm sweepy-stand-wan sweepy-stand-vpn >/dev/null 2>&1 || true
}
cleanup() {
	code=$?
	trap - EXIT
	if [ "$code" -ne 0 ]; then
		docker exec -w /srv/sweepy "$server" docker compose ps -a 2>/dev/null || true
		docker exec -w /srv/sweepy "$server" docker compose logs --tail 8 2>/dev/null || true
	fi
	rm -rf "$tmp"
	if [ -z "${KEEP:-}" ]; then
		remove
		docker image rm sweepy-stand sweepy-stand-app sweepy-stand-db sweepy-stand-caddy >/dev/null 2>&1 || true
	fi
	exit "$code"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

fail() { echo "FAIL: $1" >&2; exit 1; }
ok() { echo "ok: $1"; }
check() {
	[ "$2" = "$3" ] || fail "$1: got $2, want $3"
	ok "$1 ($2)"
}
srv() { docker exec -i -w /srv/sweepy "$server" "$@"; }
compose() { srv docker compose "$@"; }
# The clients. The address of the server is in ADDR.
outside() { docker exec -e ADDR="${ADDR:-$wan.10}" -e TTL -e TIMEOUT -e OUT sweepy-stand-outside "$@"; }
inside() { docker exec -e ADDR="${ADDR:-$vpn.10}" -e TTL -e TIMEOUT -e OUT sweepy-stand-inside "$@"; }
guest() { docker exec -e ADDR="${ADDR:-$vpn.10}" -e TTL -e TIMEOUT -e OUT sweepy-stand-guest "$@"; }
eventually() {
	what=$1
	shift
	i=0
	until "$@" >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 90 ] || fail "$what: not within 90 seconds"
		sleep 1
	done
	ok "$what"
}
# The note "none" of a client is never created.
public_ready() { [ "$(outside note status none)" = 404 ]; }
internal_ready() { inside curl -sf --cacert /ca.pem -m 5 -o /dev/null --resolve "sweepy-create.test:443:$vpn.10" https://sweepy-create.test/api/config; }
ready() { public_ready && internal_ready; }
no_files() { [ "$(compose exec -T app /sweepy status 2>/dev/null | sed -n 's/.*"files":\([0-9]*\).*/\1/p')" = 0 ]; }
# A note is made in the VPN and copied to the client in the internet.
create() {
	inside note new "$@"
	check "creation of $1" "$(inside note put "$1")" 201
	share "$1"
}
share() { docker exec sweepy-stand-inside tar -C /notes -cf - "$1" | docker exec -i sweepy-stand-outside tar -C /notes -xf -; }
state() { outside note status "$1" >/dev/null; outside sed -n 's/.*"state":"\([a-z]*\)".*/\1/p' "/notes/$1/out"; }
same() { outside cmp -s "/notes/$1/out" "/notes/$1/container" || fail "content of $1 differs"; }

echo "== Building"
docker build -q -t sweepy-stand-app . >/dev/null
docker build -q -t sweepy-stand scripts/stand >/dev/null
for image in "db $(sed -n 's/^ *image: *\(postgres:.*\)$/\1/p' compose.yaml)" "caddy $(sed -n 's/^ *image: *\(caddy:.*\)$/\1/p' deploy/compose.yaml)"; do
	docker image inspect "${image#* }" >/dev/null 2>&1 || docker pull -q "${image#* }" >/dev/null
	docker tag "${image#* }" "sweepy-stand-${image%% *}"
done

echo "== Starting the server and the clients"
remove
docker network create --ipv6 --subnet "$wan.0/24" --subnet "$wan6:/64" sweepy-stand-wan >/dev/null
docker network create --internal --subnet "$vpn.0/24" sweepy-stand-vpn >/dev/null
docker create --privileged --name "$server" --hostname server --network sweepy-stand-wan --ip "$wan.10" --ip6 "$wan6:10" \
	-e DOCKER_TLS_CERTDIR= sweepy-stand dockerd --host unix:///var/run/docker.sock >/dev/null
docker network connect --ip "$vpn.10" sweepy-stand-vpn "$server"
docker start "$server" >/dev/null
docker run -d --init --cap-add NET_ADMIN --name sweepy-stand-outside --network sweepy-stand-wan --ip "$wan.20" --ip6 "$wan6:20" --entrypoint sleep sweepy-stand infinity >/dev/null
docker run -d --init --name sweepy-stand-inside --network sweepy-stand-vpn --ip "$vpn.130" --entrypoint sleep sweepy-stand infinity >/dev/null
# In the VPN, but not in the network of the employees
docker run -d --init --name sweepy-stand-guest --network sweepy-stand-vpn --ip "$vpn.20" --entrypoint sleep sweepy-stand infinity >/dev/null
# The employees reach the public entrance too.
docker network connect --ip "$wan.30" sweepy-stand-wan sweepy-stand-inside
docker exec "$server" mkdir -p /srv/sweepy
eventually "Docker of the server" srv docker info
docker save sweepy-stand-app sweepy-stand-db sweepy-stand-caddy | srv docker load >/dev/null

# Names in the certificates, and a CA that only the clients know
srv mkdir -p /etc/sweepy/certs/public /etc/sweepy/certs/internal
srv sh -euc 'umask 077; cd /etc/sweepy/certs
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj "/CN=Stand CA" -keyout ca.key -out ca.pem 2>/dev/null'
make_cert() {
	srv sh -euc "umask 077; cd /etc/sweepy/certs
		openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=$2 -keyout $1/privkey.new -out $1/csr 2>/dev/null
		printf 'subjectAltName=DNS:$2\n' >$1/ext
		openssl x509 -req -in $1/csr -CA ca.pem -CAkey ca.key -CAcreateserial -days ${3:-30} -extfile $1/ext -out $1/fullchain.new 2>/dev/null
		mv $1/privkey.new $1/privkey.pem; mv $1/fullchain.new $1/fullchain.pem; rm $1/csr $1/ext"
}
make_cert public sweepy.test
make_cert internal sweepy-create.test
for client in outside inside guest; do
	srv cat /etc/sweepy/certs/ca.pem | docker exec -i "sweepy-stand-$client" sh -c 'cat >/ca.pem; mkdir -p /notes'
	docker exec "sweepy-stand-$client" note new none
	docker cp -q deploy/verify.sh "sweepy-stand-$client:/verify.sh"
done

password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
tar -cf - compose.yaml deploy | srv tar -xf -
# Replaces a setting, or adds it when it is missing or only commented out in the example.
set_env() { srv sh -c 'if grep -q "^$1=" .env; then sed -i "s|^$1=.*|$1=$2|" .env; else echo "$1=$2" >>.env; fi' sh "$1" "$2"; }
srv cp deploy/env.example .env
set_env COMPOSE_FILE compose.yaml:deploy/compose.yaml:/stand.yaml
set_env CREATE_ACCESS network
set_env TLS_MODE files
set_env POSTGRES_PASSWORD "$password"
set_env PUBLIC_HOST sweepy.test
set_env CREATE_HOST sweepy-create.test
set_env PUBLIC_BIND "$wan.10 $wan6:10"
set_env INTERNAL_BIND "$vpn.10"
set_env CREATE_ALLOWED_NETWORKS "$vpn.128/25 fd00::/64"
set_env PUBLIC_RATE_PER_MINUTE 10000
# The values the checks were written for; the example is stricter for CREATE_ACCESS=public.
set_env CREATE_RATE_PER_MINUTE 60
set_env MAX_CONCURRENT_UPLOADS 16
# The disk of the machine that runs the stand does not matter.
set_env STORAGE_MIN_FREE_BYTES 0


echo "== Start while the VPN is down"
vpn_if=$(srv ip -o -4 addr show to "$vpn.10" | awk '{print $2}')
srv ip addr del "$vpn.10/24" dev "$vpn_if"
compose up -d --quiet-pull >/dev/null 2>&1
eventually "the public entrance works without the VPN" public_ready
check "the internal entrance does not start elsewhere" "$(srv ss -Hltn '( sport = :443 )' | awk '{print $4}' | sort | xargs)" "$wan.10:443 [$wan6:10]:443"
srv ip addr add "$vpn.10/24" dev "$vpn_if"
eventually "the internal entrance starts when the VPN is up" internal_ready

echo "== Network boundary"
# The client in the internet sends packets for the internal address to the server, like a neighbour could.
outside ip route add "$vpn.0/24" via "$wan.10"
outside ip route add 172.31.91.0/29 via "$wan.10"
outside note new none
check "without a firewall: creation from the internet through the internal address" "$(ADDR=$vpn.10 outside note put none)" 403
check "the same with a forged address" "$(ADDR=$vpn.10 outside note put none -H "X-Forwarded-For: $vpn.130" -H "X-Real-IP: $vpn.130" -H "Forwarded: for=$vpn.130")" 403
check "from the VPN, but not the network of the employees" "$(guest note put none)" 403
check "the same with a forged address" "$(guest note put none -H "X-Forwarded-For: $vpn.130")" 403
check "the proxy refuses by itself" "$(guest cat /notes/none/out)" ""
# Without the proxy, from the host: what the service does with the address the proxy names
direct() { srv curl -s -m 5 -o /dev/null -w '%{http_code}' -H 'Host: sweepy-create.test' "$@" http://172.31.91.2:8081/api/config; }
check "the service refuses a client without an address" "$(direct)" 403
check "the service refuses others by itself" "$(direct -H "X-Forwarded-For: $vpn.20")" 403
check "the service lets the employees in" "$(direct -H "X-Forwarded-For: $vpn.130")" 200
for port in 8080 8081; do
	srv curl -s -m 3 -o /dev/null "http://172.31.91.2:$port/healthz" || fail "this check cannot see the service"
	if outside curl -s -m 3 -o /dev/null "http://172.31.91.2:$port/healthz"; then fail "the service is reachable without the proxy"; fi
done
ok "the network of the service is not reachable from the internet"
srv sed -e "s/\"wg0\"/\"$vpn_if\"/" -e "s|10.0.0.0/24|$vpn.128/25|" -e "s/10.0.0.2/$vpn.10/" deploy/firewall.nft >"$tmp/firewall.nft"
srv nft -f - <"$tmp/firewall.nft"
srv nft -f - <"$tmp/firewall.nft" # may be loaded again
verify() {
	docker exec -e PUBLIC_HOST=sweepy.test -e CREATE_HOST=sweepy-create.test -e PUBLIC_ADDRS="$2" \
		-e INTERNAL_ADDR="$vpn.10" -e CURL_OPTIONS="--cacert /ca.pem" "sweepy-stand-$1" /verify.sh "$1" >"$tmp/verify" 2>&1 ||
		{ cat "$tmp/verify"; fail "verify.sh $1"; }
	ok "verify.sh $1: $(grep -c ^ok: "$tmp/verify") checks"
}
verify outside "$wan.10 $wan6:10"
verify inside "$wan.10 $wan6:10"
if guest curl -sk -m 5 -o /dev/null --connect-to "::$vpn.10:" https://sweepy-create.test/; then fail "the firewall lets a guest in"; fi
ok "the firewall stops others in the VPN"

echo "== Addresses of clients"
set_env PUBLIC_RATE_PER_MINUTE 60
compose up -d >/dev/null 2>&1
eventually "restart with a small limit" public_ready
codes=$(outside sh -c 'i=0; while [ $i -lt 90 ]; do i=$((i+1)); OUT=/dev/null note status none -H "X-Forwarded-For: 192.0.2.$i"; echo; done' | sort | uniq -c | awk '{print $2}' | xargs)
check "a forged address does not evade the limit" "$codes" "404 429"
check "another client has its own limit" "$(ADDR=$wan.10 inside note status none)" 404
check "IPv6 has its own limit" "$(ADDR=$wan6:10 outside note status none)" 404
set_env PUBLIC_RATE_PER_MINUTE 10000
compose up -d >/dev/null 2>&1
eventually "restart with a large limit" public_ready

echo "== Single use"
create race 2000000
outside sh -c 'i=0; while [ $i -lt 100 ]; do i=$((i+1)); (OUT=/notes/race/out.$i note read race >/notes/race/code.$i) & done; wait'
codes=$(outside sh -c 'cat /notes/race/code.* | sed "s/.../&\n/g" | sort | uniq -c | xargs')
check "100 parallel reads" "$codes" "1 200 99 410"
outside sh -c 'for f in /notes/race/out.*; do if cmp -s $f /notes/race/container; then echo same; fi; done' | grep -qx same || fail "nobody got the content"
create revoked
check "revocation" "$(outside note revoke revoked)" 200
check "read of a revoked note" "$(outside note read revoked)" 410
TTL=3 create expiring
sleep 4
check "read of an expired note" "$(outside note read expiring)" 410
check "its state" "$(state expiring)" expired
eventually "cleanup removes all contents" no_files

echo "== Interrupted connections"
create survivor
compose stop app >/dev/null 2>&1
check "read while the service is stopped" "$(outside note read survivor)" 502
# Instead of the service: counts requests and closes the connection without an answer.
srv docker run -d --name fake --network sweepy_front --ip 172.31.91.2 --entrypoint sh sweepy-stand-db -c \
	'printf "#!/bin/sh\nhead -n 1 >>/tmp/requests\n" >/tmp/h; chmod +x /tmp/h; touch /tmp/requests; exec nc -lk -p 8080 -e /tmp/h' >/dev/null
sleep 1
check "read without an answer" "$(outside note read survivor -H 'Idempotency-Key: 1' -H 'X-Idempotency-Key: 1')" 502
check "the same over HTTP/1.1" "$(outside note read survivor --http1.1 -H 'Idempotency-Key: 1')" 502
check "the proxy did not repeat them" "$(srv docker exec fake grep -c 'POST.*/read' /tmp/requests)" 2
srv docker rm -f fake >/dev/null
compose start app >/dev/null 2>&1
eventually "the service is back" public_ready
check "the note is still available" "$(state survivor)" available
check "read" "$(outside note read survivor)" 200
same survivor

create slow 20000000
old=$(srv openssl x509 -in /etc/sweepy/certs/public/fullchain.pem -noout -fingerprint)
outside note read slow --limit-rate 2M >"$tmp/code" &
reader=$!
sleep 3
make_cert public sweepy.test 20
# What the manual says to run after a certificate is renewed
start=$(date +%s)
compose exec -T proxy-public caddy reload --force --config /etc/caddy/public.Caddyfile --address unix//run/caddy/admin.sock >/dev/null 2>&1 || fail "reload"
echo "   reload took $(($(date +%s) - start)) s"
kill -0 "$reader" || fail "the delivery ended before the reload"
served=$(srv sh -c "openssl s_client -connect $wan.10:443 -servername sweepy.test </dev/null 2>/dev/null | openssl x509 -noout -fingerprint")
[ "$served" != "$old" ] || fail "the old certificate is still served"
ok "a renewed certificate is served"
wait "$reader" || true
check "a delivery survives the reload" "$(cat "$tmp/code")" 200
same slow
# A client that disappears
create lost 20000000
TIMEOUT=2 outside note read lost --limit-rate 1M >/dev/null
check "an interrupted delivery is not repeated" "$(outside note read lost)" 410

if [ -n "${SLOW:-}" ]; then
	echo "== Slow clients"
	# Only the way to the client in the VPN is slow.
	srv sh -euc 'dev=$(ip -o addr show to '"$wan.10"' | awk "{print \$2}")
		tc qdisc add dev $dev root handle 1: prio bands 4 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0
		tc qdisc add dev $dev parent 1:4 tbf rate 64kbit burst 4kb latency 3s
		tc filter add dev $dev parent 1: protocol ip u32 match ip dst '"$wan.30"'/32 flowid 1:4'
	slow_notes="line fast-then-slow-1 fast-then-slow-2 slow-1 slow-2"
	for note in $slow_notes; do create "$note" 12000000; done
	# Reads 8 MB at once and the rest at 7.5 kB/s.
	docker exec -i sweepy-stand-outside sh -c 'cat >/fast-then-slow; chmod +x /fast-then-slow' <<-'END'
		#!/bin/sh
		# name and the version of HTTP
		mkfifo /notes/$1/pipe
		OUT=/notes/$1/pipe note read $1 $2 >/notes/$1/code &
		{
			head -c 8000000
			while dd bs=7500 count=1 iflag=fullblock 2>/dev/null >/tmp/part.$1 && [ -s /tmp/part.$1 ]; do cat /tmp/part.$1; sleep 1; done
		} </notes/$1/pipe >/notes/$1/out
		wait
		cat /notes/$1/code
	END
	ADDR=$wan.10 TIMEOUT=3000 inside note read line >"$tmp/line" &
	TIMEOUT=3000 outside note read slow-1 --http1.1 --limit-rate 7500 >"$tmp/slow-1" &
	TIMEOUT=3000 outside note read slow-2 --http2 --limit-rate 7500 >"$tmp/slow-2" &
	TIMEOUT=3000 outside /fast-then-slow fast-then-slow-1 --http1.1 >"$tmp/fast-then-slow-1" &
	TIMEOUT=3000 outside /fast-then-slow fast-then-slow-2 --http2 >"$tmp/fast-then-slow-2" &
	wait
	for note in $slow_notes; do check "delivery of $note" "$(cat "$tmp/$note")" 200; done
	for note in fast-then-slow-1 fast-then-slow-2 slow-1 slow-2; do same $note; done
	inside cmp -s /notes/line/out /notes/line/container || fail "content of line differs"
	ok "contents are intact"
fi

echo "== Backup and restoring"
create issued-later
create never-read
create ended
check "read before the backup" "$(outside note read ended)" 200
TTL=8 create expires-later
dump=$(srv deploy/backup.sh /var/backups/sweepy)
check "read after the backup" "$(outside note read issued-later)" 200
create after-backup
srv deploy/status.sh /var/backups/sweepy >"$tmp/status" 2>&1 || { cat "$tmp/status"; fail "status.sh"; }
ok "status.sh: $(tail -n 1 "$tmp/status")"
# A copy of the contents, as a snapshot of the disk could hold, must not help either.
srv sh -c 'cp -a "$(docker volume inspect -f "{{.Mountpoint}}" sweepy_content)" /var/backups/contents'
if srv deploy/restore.sh .env --yes >/dev/null 2>&1; then fail "a wrong file is restored"; fi
check "a wrong file does not stop the service" "$(outside note status never-read)" 200
srv cp "$dump" /tmp/damaged.dump
srv truncate -s -300 /tmp/damaged.dump
if srv deploy/restore.sh /tmp/damaged.dump --yes >/dev/null 2>&1; then fail "a damaged file is restored"; fi
check "neither does a damaged one" "$(outside note status never-read)" 200
# A complete dump that cannot be used: closing the notes fails, so everything must be undone.
compose exec -T db createdb -U sweepy other
compose exec -T db psql -U sweepy -d other -qc 'CREATE TABLE notes (id int)'
compose exec -T db pg_dump -U sweepy -d other -Fc >"$tmp/other.dump"
compose exec -T db dropdb -U sweepy other
srv sh -c 'cat >/tmp/other.dump' <"$tmp/other.dump"
# Not the available notes: expires-later may expire meanwhile. A restore would close notes; rows stay.
unchanged() { compose exec -T db psql -U sweepy -d sweepy -qAtc "SELECT count(*) FILTER (WHERE state = 'closed') || ' of ' || count(*) FROM notes" | tr -d '[:space:]'; }
before=$(unchanged)
if srv deploy/restore.sh /tmp/other.dump --yes >/dev/null 2>&1; then fail "another database is restored"; fi
check "after a failed restore the service is stopped" "$(compose ps -q --status running app proxy-public proxy-internal | wc -l)" 0
check "and the database is unchanged" "$(unchanged)" "$before"
docker restart "$server" >/dev/null
eventually "the server restarts" srv docker info
check "the service stays stopped" "$(compose ps -q --status running app proxy-public proxy-internal | wc -l)" 0
compose up -d --wait db >/dev/null 2>&1
compose exec -T db psql -U sweepy -d sweepy -qc 'CREATE TABLE newer (id int)'
# Closing fails after the database is restored: nothing may become available even for a moment.
set_env CREATE_ALLOWED_NETWORKS 0.0.0.0/0
if srv deploy/restore.sh "$dump" --yes >/dev/null 2>&1; then fail "restored although closing failed"; fi
check "nothing is available if restoring stops halfway" "$(compose exec -T db psql -U sweepy -d sweepy -qAtc "SELECT count(*) FILTER (WHERE state = 'available') || ' of ' || (count(*) > 0) FROM notes" | tr -d '[:space:]')" 0oftrue
set_env CREATE_ALLOWED_NETWORKS "$vpn.128/25 fd00::/64"
srv deploy/restore.sh "$dump" --yes >"$tmp/restore" 2>&1 || { cat "$tmp/restore"; fail "restore.sh"; }
check "nothing is available before the start" "$(compose exec -T db psql -U sweepy -d sweepy -qAtc "SELECT count(*) FROM notes WHERE state = 'available'" | tr -d '[:space:]')" 0
check "objects newer than the backup are gone" "$(compose exec -T db psql -U sweepy -d sweepy -qAtc "SELECT to_regclass('newer') IS NULL" | tr -d '[:space:]')" t
volume=$(srv docker volume inspect -f '{{.Mountpoint}}' sweepy_content)
check "contents are removed before the start" "$(srv find "$volume" -type f | wc -l)" 0
srv sh -c "cp -a /var/backups/contents/notes/. $volume/notes/"
compose up -d >/dev/null 2>&1
eventually "the service starts after restoring" ready
for note in issued-later never-read; do
	check "state of $note" "$(state $note)" closed
	check "read of $note" "$(outside note read $note)" 410
done
check "state of ended" "$(state ended)" issued
check "state of expires-later" "$(state expires-later)" expired
check "note created after the backup" "$(outside note status after-backup)" 404
eventually "cleanup removes returned contents of closed notes" sh -c "[ \$(docker exec $server find $volume/notes -type f | wc -l) -le 1 ]"
create fresh
check "a new note works" "$(outside note read fresh)" 200

echo "== Restart of the server"
create kept
docker restart "$server" >/dev/null
eventually "the server restarts" srv docker info
eventually "everything starts by itself" ready
check "read after the restart" "$(outside note read kept)" 200
same kept

echo "== Problems are reported"
srv deploy/status.sh >"$tmp/status" 2>&1 || { cat "$tmp/status"; fail "status.sh"; }
compose stop proxy-internal >/dev/null 2>&1
make_cert public sweepy.test 10
if srv deploy/status.sh /nonexistent >"$tmp/status" 2>&1; then fail "status.sh sees no problems"; fi
for problem in 'proxy-internal is exited' 'public certificate is missing or expires' 'internal entrance answers 000' 'another certificate than the file' 'no backup'; do
	grep -q "PROBLEM.*$problem" "$tmp/status" || { cat "$tmp/status"; fail "not reported: $problem"; }
done
ok "status.sh reports $(grep -c PROBLEM "$tmp/status") problems"
compose start proxy-internal >/dev/null 2>&1
compose stop app >/dev/null 2>&1
if compose run --rm -T app status >"$tmp/status" 2>/dev/null; then fail "status succeeds in spite of problems"; fi
check "status without the service" "$(grep -o '"problems":.*\]' "$tmp/status")" '"problems":["not_running"]'
compose start app >/dev/null 2>&1

echo "== Secrets"
# Logs of every container with their files, and backups
srv sh -c 'cat /var/lib/docker/containers/*/*-json.log*; cat /var/backups/sweepy/*.dump' >"$tmp/seen"
srv sh -c 'for f in /var/backups/sweepy/*.dump; do docker exec -i sweepy-db-1 pg_restore -f - <$f; done' >"$tmp/backup.sql"
grep -qF 'POST /api/notes/{id}/read' "$tmp/seen" || fail "no requests in the logs"
grep -q 'connection refused\|no route to host\|EOF' "$tmp/seen" || fail "no errors of the proxy in the logs"
grep -q 'COPY public.notes' "$tmp/backup.sql" || fail "no notes in the backup"
# values file…: these files of all notes, one per line
values() { docker exec sweepy-stand-inside sh -c 'for f in "$@"; do for n in /notes/*; do cat "$n/$f"; echo; done; done' sh "$@"; }
values read manage read-hash manage-hash content >"$tmp/secrets"
[ "$(awk 'length < 43' "$tmp/secrets" | wc -l)" = 0 ] || fail "wrong list of secrets"
values id >"$tmp/ids"
grep -aqFf "$tmp/ids" "$tmp/seen" || fail "this check cannot see values in the logs"
echo "$password" >>"$tmp/secrets"
if grep -aqFf "$tmp/secrets" "$tmp/seen"; then fail "a secret is in the logs or backups"; fi
if grep -aqF -e "$wan.20" -e "$wan6:20" -e "$vpn.130" -e Bearer -e uthorization "$tmp/seen"; then fail "an address or a header is in the logs"; fi
# hex files: what the backups would hold, as PostgreSQL prints it
hex() {
	values "$@" | while read -r secret; do
		printf '%s=' "$secret" | tr -- '-_' '+/' | base64 -d | od -An -tx1 | tr -d ' \n'
		echo
	done
}
hex read-hash manage-hash >"$tmp/hashes"
hex read manage >"$tmp/tokens"
grep -qFf "$tmp/hashes" "$tmp/backup.sql" || fail "this check cannot see the hashes in a backup"
if grep -qFf "$tmp/tokens" "$tmp/backup.sql"; then fail "a token is in a backup"; fi
ok "no secrets in $(wc -c <"$tmp/seen") bytes of logs and backups; looked for $(wc -l <"$tmp/secrets")"

echo "== Without the VPN, a certificate from ACME"
docker image inspect "$pebble_image" >/dev/null 2>&1 || docker pull -q "$pebble_image" >/dev/null
# Validates on the standard ports, as Let's Encrypt does, and resolves the name from /etc/hosts.
cat >"$tmp/pebble.json" <<-END
	{"pebble": {"listenAddress": "0.0.0.0:14000", "managementListenAddress": "0.0.0.0:15000",
		"certificate": "test/certs/localhost/cert.pem", "privateKey": "test/certs/localhost/key.pem",
		"httpPort": 80, "tlsPort": 443, "ocspResponderURL": "", "externalAccountBindingRequired": false}}
END
docker run -d --name sweepy-stand-acme --network sweepy-stand-wan --ip "$wan.40" --add-host "sweepy.test:$wan.10" \
	-e PEBBLE_VA_NOSLEEP=1 -e PEBBLE_WFE_NONCEREJECT=0 -v "$tmp/pebble.json:/pebble.json:ro" \
	"$pebble_image" -config /pebble.json >/dev/null
# Caddy must trust the API of Pebble; the clients must trust what it issues.
# The image has no shell and no cat.
docker cp sweepy-stand-acme:/test/certs/pebble.minica.pem - | tar -xO | srv sh -c 'cat >/etc/sweepy/acme-api.pem'
srv openssl x509 -in /etc/sweepy/acme-api.pem -noout || fail "no certificate of the ACME CA"
eventually "the ACME CA starts" sh -c "docker exec sweepy-stand-outside curl -skf -o /acme.pem https://$wan.40:15000/roots/0"
srv sed -i 's|^\(\s*\)ca {\$ACME_CA}$|&\n\1ca_root /acme-api.pem|' deploy/caddy/tls/acme.caddy
srv sh -c 'cat >acme.yaml' <<-END
	services:
	  proxy-public:
	    extra_hosts: ["pebble:$wan.40"]
	    volumes: ["/etc/sweepy/acme-api.pem:/acme-api.pem:ro"]
END
# What docs/deployment.md says to do when the mode changes
compose down >/dev/null 2>&1
srv sed -i '/^CREATE_HOST=/d' .env
set_env CREATE_ACCESS public
set_env TLS_MODE acme
set_env ACME_CA https://pebble:14000/dir
set_env COMPOSE_FILE compose.yaml:deploy/compose.yaml:/stand.yaml:acme.yaml
check "the internal entrance is off" "$(compose config --services | grep -c proxy-internal)" 0
compose up -d >/dev/null 2>&1
acme_ready() { docker exec sweepy-stand-outside curl -sf --cacert /acme.pem -m 5 -o /dev/null --resolve "sweepy.test:443:$wan.10" https://sweepy.test/healthz; }
eventually "the public entrance gets a certificate" acme_ready
check "only the public addresses listen" "$(srv ss -Hltn '( sport = :80 or sport = :443 )' | awk '{print $4}' | sort -u | xargs)" \
	"$wan.10:443 $wan.10:80 [$wan6:10]:443 [$wan6:10]:80"
docker exec -e PUBLIC_HOST=sweepy.test -e PUBLIC_ADDRS="$wan.10 $wan6:10" -e CURL_OPTIONS="--cacert /acme.pem" \
	sweepy-stand-outside /verify.sh public >"$tmp/verify" 2>&1 || { cat "$tmp/verify"; fail "verify.sh public"; }
ok "verify.sh public: $(grep -c ^ok: "$tmp/verify") checks"
check "nothing answers on the internal address" "$(ADDR=$vpn.10 guest curl -s -m 5 -o /dev/null -w '%{http_code}' --resolve "sweepy.test:443:$vpn.10" -k https://sweepy.test/healthz)" 000
fingerprint() { srv sh -c "openssl s_client -connect $wan.10:443 -servername sweepy.test </dev/null 2>/dev/null | openssl x509 -noout -fingerprint"; }
before=$(fingerprint)
docker stop sweepy-stand-acme >/dev/null
compose restart proxy-public >/dev/null 2>&1
eventually "a restart works without the CA" acme_ready
check "the certificate is kept" "$(fingerprint)" "$before"
srv deploy/status.sh >"$tmp/status" 2>&1 || { cat "$tmp/status"; fail "status.sh"; }
ok "status.sh: $(tail -n 1 "$tmp/status")"
compose stop proxy-public >/dev/null 2>&1
if srv deploy/status.sh >"$tmp/status" 2>&1; then fail "status.sh sees no problems"; fi
for problem in 'proxy-public is exited' 'public entrance answers 000' 'served public certificate is missing'; do
	grep -q "PROBLEM.*$problem" "$tmp/status" || { cat "$tmp/status"; fail "not reported: $problem"; }
done
grep -q 'proxy-internal' "$tmp/status" && fail "status.sh looks for the internal entrance"
ok "status.sh reports $(grep -c PROBLEM "$tmp/status") problems"
echo "PASS"
