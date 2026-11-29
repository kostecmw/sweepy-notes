#!/bin/sh
# Checks the entrances from another machine. Needs curl, openssl and the names in DNS, or
# PUBLIC_ADDRS and INTERNAL_ADDR to bypass it.
#
# CREATE_ACCESS=network:
#   PUBLIC_HOST=… CREATE_HOST=… PUBLIC_ADDRS="203.0.113.10 2001:db8::10" INTERNAL_ADDR=10.0.0.2 \
#     deploy/verify.sh outside     from the internet, without the VPN
#     deploy/verify.sh inside      from the network of the employees
# CREATE_ACCESS=public:
#   PUBLIC_HOST=… PUBLIC_ADDRS="203.0.113.10 2001:db8::10" deploy/verify.sh public
#
# "inside" and "public" create and read notes with random contents. CURL_OPTIONS may name a
# company CA: CURL_OPTIONS="--cacert ca.pem".
set -eu
mode=${1:-}
case $mode in inside | outside | public) ;; *) echo "usage: $0 inside|outside|public" >&2; exit 2 ;; esac
: "${PUBLIC_HOST:?}" "${PUBLIC_ADDRS:?}"
if [ "$mode" = public ]; then
	# Everything is on the public name, so creation is checked there.
	CREATE_HOST=$PUBLIC_HOST INTERNAL_ADDR=${PUBLIC_ADDRS%% *}
fi
: "${CREATE_HOST:?}" "${INTERNAL_ADDR:?}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM

fail() { echo "FAIL: $1" >&2; exit 1; }
check() {
	[ "$2" = "$3" ] || fail "$1: got $2, want $3"
	echo "ok: $1 ($2)"
}
bracket() { case $1 in *:*) echo "[$1]" ;; *) echo "$1" ;; esac; }
# request address host [curl arguments]: the code of the response, 000 without one. The body is
# in $tmp/out and the headers are in $tmp/headers. The last argument is the URL.
request() {
	addr=$(bracket "$1") host=$2
	shift 2
	: >"$tmp/out"
	# shellcheck disable=SC2086
	curl -s ${CURL_OPTIONS:-} --noproxy '*' -m 60 --connect-timeout 5 -o "$tmp/out" -D "$tmp/headers" -w '%{http_code}' \
		--resolve "$host:443:$addr" --resolve "$host:80:$addr" "$@" 2>/dev/null || true
}
url() { printf 'https://%s%s' "$1" "$2"; }
header() { tr -d '\r' <"$tmp/headers" | sed -n "s/^$1: *//Ip"; }
b64u() { base64 | tr -d '\n=' | tr '+/' '-_'; }
hash() { printf '%s=' "$1" | tr -- '-_' '+/' | base64 -d | openssl dgst -sha256 -binary | b64u; }
new_note() {
	id=$(head -c16 /dev/urandom | b64u)
	read_token=$(head -c32 /dev/urandom | b64u)
	manage_token=$(head -c32 /dev/urandom | b64u)
	{ printf 'SWPY\001'; head -c "${1:-100000}" /dev/urandom; } >"$tmp/container"
}
# put address host [curl arguments]
put() {
	put_addr=$1 put_host=$2
	shift 2
	request "$put_addr" "$put_host" -X PUT --data-binary "@$tmp/container" -H 'Content-Type: application/octet-stream' \
		-H "Sweepy-Read-Hash: $(hash "$read_token")" -H "Sweepy-Manage-Hash: $(hash "$manage_token")" \
		-H 'Sweepy-TTL: 300' -H "Origin: https://$CREATE_HOST" "$@" "$(url "$put_host" "/api/notes/$id")"
}
post() { request "$1" "$PUBLIC_HOST" -X POST -H "Authorization: Bearer $3" "$(url "$PUBLIC_HOST" "/api/notes/$id/$2")"; }
# The time to connect is zero only when there was no connection.
open_port() {
	connected=$(curl -s --noproxy '*' -m 5 -o /dev/null -w '%{time_connect}' "http://$(bracket "$1"):$2/" 2>/dev/null) || true
	case $connected in *[1-9]*) ;; *) return 1 ;; esac
}

new_note
for addr in $PUBLIC_ADDRS; do
	check "public entrance on $addr" "$(request "$addr" "$PUBLIC_HOST" "$(url "$PUBLIC_HOST" /healthz)")" 200
	check "public page" "$(request "$addr" "$PUBLIC_HOST" "$(url "$PUBLIC_HOST" "/n/$id")")" 200
	grep -q 'id="view-read"' "$tmp/out" || fail "wrong page on the public entrance"
	csp="default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
	[ "$(header content-security-policy)" = "$csp" ] || fail "the policy is changed or repeated"
	[ "$(header referrer-policy)" = no-referrer ] || fail "wrong Referrer-Policy"
	[ "$(header cache-control)" = no-store ] || fail "wrong Cache-Control"
	[ "$(header strict-transport-security)" = max-age=31536000 ] || fail "no Strict-Transport-Security"
	[ -z "$(header alt-svc)$(header content-encoding)" ] || fail "HTTP/3 or compression is on"
	echo "ok: headers"
	check "plain HTTP is redirected" "$(request "$addr" "$PUBLIC_HOST" "http://$PUBLIC_HOST/n/$id")" 308
	[ "$(header location)" = "https://$PUBLIC_HOST/n/$id" ] || fail "wrong redirect"
	if [ "$mode" = public ]; then
		check "landing page" "$(request "$addr" "$PUBLIC_HOST" "$(url "$PUBLIC_HOST" /)")" 200
		grep -q 'id="view-landing"' "$tmp/out" || fail "no landing page on the public entrance"
		check "creation page on the public name" "$(request "$addr" "$PUBLIC_HOST" "$(url "$PUBLIC_HOST" /api/config)")" 200
	else
		check "creation on the public name" "$(put "$addr" "$PUBLIC_HOST")" 404
		check "creation page on the public name" "$(request "$addr" "$PUBLIC_HOST" "$(url "$PUBLIC_HOST" /api/config)")" 404
	fi
	check "unknown note" "$(post "$addr" status "$read_token")" 404
	if [ "$mode" != public ] && [ "$INTERNAL_ADDR" != "$addr" ]; then
		check "internal name on $addr" "$(put "$addr" "$CREATE_HOST")" 000
		check "internal name on $addr, certificate ignored" "$(put "$addr" "$CREATE_HOST" -k)" 000
		check "internal name in Host only" "$(put "$addr" "$PUBLIC_HOST" -k -H "Host: $CREATE_HOST")" 000
	fi
	for port in 8080 8081 5432 2019; do
		if open_port "$addr" "$port"; then fail "port $port is open on $addr"; fi
	done
	open_port "$addr" 443 || fail "this check cannot see open ports"
	echo "ok: other ports are closed on $addr"
done

if [ "$mode" = outside ]; then
	for port in 80 443 8080 8081; do
		if open_port "$INTERNAL_ADDR" "$port"; then fail "port $port of the internal address is reachable"; fi
	done
	echo "ok: the internal address is not reachable"
	echo "PASS: outside"
	exit
fi

check "creation page" "$(request "$INTERNAL_ADDR" "$CREATE_HOST" "$(url "$CREATE_HOST" /)")" 200
grep -q 'id="view-form"' "$tmp/out" || fail "wrong page on the entrance for creation"
check "internal settings" "$(request "$INTERNAL_ADDR" "$CREATE_HOST" "$(url "$CREATE_HOST" /api/config)")" 200
grep -qF "\"public_base_url\":\"https://$PUBLIC_HOST\"" "$tmp/out" || fail "links lead to another address"
[ "$mode" = public ] ||
	check "reading routes on the internal name" "$(request "$INTERNAL_ADDR" "$CREATE_HOST" -X POST "$(url "$CREATE_HOST" "/api/notes/$id/status")")" 404
check "creation from another site" "$(put "$INTERNAL_ADDR" "$CREATE_HOST" -H 'Origin: https://evil.example')" 403
check "creation" "$(put "$INTERNAL_ADDR" "$CREATE_HOST")" 201
check "repeated creation" "$(put "$INTERNAL_ADDR" "$CREATE_HOST")" 200
for addr in $PUBLIC_ADDRS; do
	check "status on $addr" "$(post "$addr" status "$manage_token")" 200
done
check "read with the manage token" "$(post "${PUBLIC_ADDRS%% *}" read "$manage_token")" 404
check "read" "$(post "${PUBLIC_ADDRS%% *}" read "$read_token")" 200
cmp -s "$tmp/out" "$tmp/container" || fail "content differs"
for addr in $PUBLIC_ADDRS; do
	check "second read on $addr" "$(post "$addr" read "$read_token")" 410
done
new_note
check "second note" "$(put "$INTERNAL_ADDR" "$CREATE_HOST")" 201
check "revocation" "$(post "${PUBLIC_ADDRS%% *}" revoke "$manage_token")" 200
check "read of a revoked note" "$(post "${PUBLIC_ADDRS%% *}" read "$read_token")" 410
new_note 26221139 # the largest container
check "largest note" "$(put "$INTERNAL_ADDR" "$CREATE_HOST")" 201
check "read of the largest note" "$(post "${PUBLIC_ADDRS%% *}" read "$read_token")" 200
cmp -s "$tmp/out" "$tmp/container" || fail "content differs"
new_note 26221140
check "one byte more" "$(put "$INTERNAL_ADDR" "$CREATE_HOST")" 413
echo "PASS: $mode"
