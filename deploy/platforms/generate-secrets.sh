#!/bin/sh
# Generates what a hosted platform needs to start m7gtw and keeps the tokens
# on this machine. The gateway reads only the SHA-256 of each token, so the
# platform never holds a value that signs in.
#
#   sh generate-secrets.sh [DIRECTORY]      (default: ./m7gtw-secrets)
#
# It writes two files, mode 0600, and prints no secret:
#   tokens.env    the administrator, read-only and client tokens: keep them
#   platform.env  the five values to paste into the platform's form
# A second run keeps both files as they are: new tokens would lock out a
# gateway already deployed with the old hashes.
set -eu
umask 077
dir=${1:-m7gtw-secrets}
tokens=$dir/tokens.env
platform=$dir/platform.env

if [ -s "$tokens" ] && [ -s "$platform" ]; then
  echo "Kept the existing $tokens and $platform (nothing written)."
  exit 0
fi
if [ -e "$tokens" ] || [ -e "$platform" ]; then
  echo "Only one of $tokens and $platform exists, or one is empty: move them away and run again." >&2
  exit 1
fi

random_hex() { # 32 random bytes as 64 hexadecimal characters
  value=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
  [ "${#value}" -eq 64 ] || { echo "could not read 32 random bytes from /dev/urandom" >&2; exit 1; }
  printf '%s' "$value"
}
if command -v sha256sum >/dev/null 2>&1; then
  sha256() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { printf '%s' "$1" | shasum -a 256 | cut -d' ' -f1; }
else
  echo "sha256sum or shasum is required" >&2
  exit 1
fi

mkdir -p "$dir"
admin=gw_admin_$(random_hex)
viewer=gw_viewer_$(random_hex)
client=gw_$(random_hex)
# Written under temporary names and renamed last, so an interrupted run never
# leaves a half-written pair behind.
{
  echo "ADMIN_TOKEN=$admin"
  echo "VIEWER_TOKEN=$viewer"
  echo "CLIENT_TOKEN=$client"
} > "$tokens.tmp"
{
  echo "GATEWAY_UI_ADMIN_SHA256=$(sha256 "$admin")"
  echo "GATEWAY_UI_VIEWER_SHA256=$(sha256 "$viewer")"
  echo "GATEWAY_CLIENT_KEY_SHA256=$(sha256 "$client")"
  echo "GATEWAY_UI_SESSION_KEY=$(random_hex)"
  echo "GATEWAY_PROVIDER_ENCRYPTION_KEY=$(random_hex)"
} > "$platform.tmp"
mv "$tokens.tmp" "$tokens"
mv "$platform.tmp" "$platform"
echo "Wrote $tokens (your sign-in tokens: keep this file private) and"
echo "$platform (paste each value into the platform's form). Mode 0600."
echo "Never change GATEWAY_PROVIDER_ENCRYPTION_KEY after the first start: it encrypts the provider credentials saved in the database."
