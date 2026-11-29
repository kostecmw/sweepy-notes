#!/bin/sh
# Checks the running service on the server; meant for cron or a monitoring system:
#   deploy/status.sh [backup directory]
# Prints every problem and exits with 1 if there are any. Needs openssl, curl and ss.
set -u
cd "$(dirname "$0")/.." || exit 2
. deploy/lib.sh
problems=0
problem() { echo "PROBLEM: $1"; problems=1; }

access=$(setting CREATE_ACCESS) tls=$(setting TLS_MODE)
services="db app proxy-public"
[ "$access" = public ] || services="$services proxy-internal"
for service in $services; do
	state=$(docker compose ps -a --format '{{.State}}' "$service")
	[ "$state" = running ] || problem "$service is ${state:-missing}"
done

# The database, cleanup, quota and free space
report=$(docker compose exec -T app /sweepy status 2>&1) || problem "status: $(printf '%s' "$report" | tail -n 1)"
printf '%s\n' "$report" | head -n 1

certs=$(setting CERT_DIR)
# check_cert what host pem. Caddy renews certificates from ACME 30 days before they expire,
# so 14 days left means that renewal fails. No pipes into it: they would lose the problems.
check_cert() {
	pem=$3
	if ! printf '%s\n' "$pem" | openssl x509 -noout -checkend $((14 * 86400)) >/dev/null 2>&1; then
		problem "the $1 certificate is missing or expires within 14 days"
	elif ! printf '%s\n' "$pem" | openssl x509 -noout -checkhost "$2" | grep -q 'does match'; then
		problem "the $1 certificate is not for $2"
	fi
}
# from_file kind: whether the certificate of the entrance is a file in CERT_DIR
from_file() { [ "$1" = internal ] || [ "$tls" != acme ]; }
if from_file public; then check_cert public "$(setting PUBLIC_HOST)" "$(cat "$certs/public/fullchain.pem" 2>/dev/null)"; fi
[ "$access" = public ] || check_cert internal "$(setting CREATE_HOST)" "$(cat "$certs/internal/fullchain.pem" 2>/dev/null)"

served() { openssl s_client -connect "$1:443" -servername "$2" </dev/null 2>/dev/null | openssl x509 2>/dev/null; }
# check_entry name host addresses codes: what the proxies really answer. The internal entrance
# may refuse the server itself; that answer also proves that it works.
check_entry() {
	for addr in $3; do
		case $addr in *:*) addr="[$addr]" ;; esac
		# -k: certificates are checked separately, and the server may not know a company CA.
		code=$(curl -ks -o /dev/null -m 10 -w '%{http_code}' --noproxy '*' --resolve "$2:443:$addr" "https://$2/healthz")
		case " $4 " in *" $code "*) ;; *) problem "the $1 entrance answers $code on $addr" ;; esac
		if from_file "$1"; then
			# A renewed certificate is used only after "caddy reload".
			served=$(served "$addr" "$2" | openssl x509 -noout -fingerprint 2>/dev/null)
			file=$(openssl x509 -in "$certs/$1/fullchain.pem" -noout -fingerprint 2>/dev/null)
			[ "$served" = "$file" ] || problem "the $1 entrance serves another certificate than the file on $addr"
		else
			check_cert "served $1" "$2" "$(served "$addr" "$2")"
		fi
	done
}
check_entry public "$(setting PUBLIC_HOST)" "$(setting PUBLIC_BIND)" "200"
[ "$access" = public ] || check_entry internal "$(setting CREATE_HOST)" "$(setting INTERNAL_BIND)" "200 403"

# Nothing but the proxies may listen, and the internal one only on its own address
internal=
[ "$access" = public ] || internal=$(setting INTERNAL_BIND)
allowed=" $(setting PUBLIC_BIND) $internal "
for socket in $(ss -Hltn '( sport = :80 or sport = :443 or sport = :8080 or sport = :8081 or sport = :5432 )' | awk '{print $4}'); do
	addr=$(printf '%s' "${socket%:*}" | tr -d '[]')
	case ${socket##*:} in
	80 | 443) case $allowed in *" $addr "*) ;; *) problem "unexpected listener on $socket" ;; esac ;;
	*) problem "unexpected listener on $socket" ;;
	esac
done
[ -z "$(docker compose ps --format '{{range .Publishers}}{{if .PublishedPort}}{{.PublishedPort}} {{end}}{{end}}' | tr -d ' \n')" ] ||
	problem "Docker publishes ports of the service"

if [ $# -ge 1 ]; then
	[ -n "$(find "$1" -maxdepth 1 -name 'sweepy-*.dump' -mmin -1560 2>/dev/null)" ] || problem "no backup from the last 26 hours in $1"
fi
[ "$problems" = 0 ] && echo OK
exit "$problems"
