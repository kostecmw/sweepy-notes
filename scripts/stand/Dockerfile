# The server of the stand is a container with its own Docker; the clients use the same image.
FROM docker:28.5.2-dind@sha256:2a232a42256f70d78e3cc5d2b5d6b3276710a0de0596c145f627ecfae90282ac
RUN apk add --no-cache coreutils curl findutils iproute2 iproute2-tc nftables openssl
COPY note.sh /usr/local/bin/note
COPY compose.yaml /stand.yaml
