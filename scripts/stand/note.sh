#!/bin/sh
# A client of the stand. Notes are kept in /notes/<name>, so the checks can look for their secrets.
#   note new name [bytes]                  makes secrets and contents
#   note put name [curl arguments]         creates the note, prints the code
#   note status|read|revoke name [curl arguments]   the response is in /notes/<name>/out
# ADDR is the address to connect to.
set -eu
command=$1 name=$2
shift 2
dir=/notes/$name
b64u() { base64 | tr -d '\n=' | tr '+/' '-_'; }
hash() { printf '%s=' "$1" | tr -- '-_' '+/' | base64 -d | openssl dgst -sha256 -binary | b64u; }
# call host [curl arguments]
call() {
	host=$1
	shift
	case $ADDR in *:*) addr="[$ADDR]" ;; *) addr=$ADDR ;; esac
	curl -s --cacert /ca.pem -m "${TIMEOUT:-60}" --connect-timeout 5 -o "${OUT:-$dir/out}" -w '%{http_code}' --resolve "$host:443:$addr" "$@" || true
}

case $command in
new)
	mkdir -p "$dir"
	head -c16 /dev/urandom | b64u >"$dir/id"
	head -c32 /dev/urandom | b64u >"$dir/read"
	head -c32 /dev/urandom | b64u >"$dir/manage"
	hash "$(cat "$dir/read")" >"$dir/read-hash"
	hash "$(cat "$dir/manage")" >"$dir/manage-hash"
	{ printf 'SWPY\001'; head -c "${1:-100000}" /dev/urandom | base64 -w0 | head -c "${1:-100000}"; } >"$dir/container"
	tail -c 60 "$dir/container" >"$dir/content"
	;;
put)
	call sweepy-create.test -X PUT --data-binary "@$dir/container" -H 'Content-Type: application/octet-stream' \
		-H "Sweepy-Read-Hash: $(cat "$dir/read-hash")" -H "Sweepy-Manage-Hash: $(cat "$dir/manage-hash")" \
		-H "Sweepy-TTL: ${TTL:-3600}" -H 'Origin: https://sweepy-create.test' "$@" "https://sweepy-create.test/api/notes/$(cat "$dir/id")"
	;;
status | read | revoke)
	token=read
	[ "$command" != revoke ] || token=manage
	call sweepy.test -X POST -H "Authorization: Bearer $(cat "$dir/$token")" "$@" "https://sweepy.test/api/notes/$(cat "$dir/id")/$command"
	;;
esac
