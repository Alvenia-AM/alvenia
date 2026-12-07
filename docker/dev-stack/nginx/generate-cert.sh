#!/bin/sh
# SPDX-License-Identifier: EUPL-1.2
# Generates a self-signed TLS cert for the dev domain, unless one naming that exact domain is valid for 30 more days.
set -e

CERT_DIR=/certs
DOMAIN="${TLS_DOMAIN:-alvenia.localhost}"
CRT="$CERT_DIR/dev.crt"
KEY="$CERT_DIR/dev.key"

if [ -f "$CRT" ] && [ -f "$KEY" ] && openssl x509 -in "$CRT" -noout -checkend 2592000 >/dev/null && openssl x509 -in "$CRT" -noout -ext subjectAltName | tr ',' '\n' | sed 's/^ *//' | grep -Fxq "DNS:$DOMAIN"; then
	echo "[cert-init] Valid cert for $DOMAIN already present, skipping generation."
	exit 0
fi

mkdir -p "$CERT_DIR"
openssl req -x509 -newkey rsa:4096 -sha256 -days 825 -nodes -keyout "$KEY" -out "$CRT" -subj "/CN=$DOMAIN/O=Alvenia Dev" -addext "subjectAltName=DNS:$DOMAIN,DNS:localhost,IP:127.0.0.1"
chmod 644 "$CRT"
# Only the owner reads the key: nginx loads it as root.
chmod 600 "$KEY"
# Owned by the developer, so the files can be removed without root.
chown "${HOST_UID:-1000}:${HOST_GID:-1000}" "$CERT_DIR" "$CRT" "$KEY"
echo "[cert-init] Generated self-signed cert for $DOMAIN (valid 825 days)."
