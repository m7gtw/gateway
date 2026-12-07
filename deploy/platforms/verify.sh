#!/bin/sh
# Checks a deployed m7gtw from outside: health, the console, the API key and
# the console sign-in. It calls no provider and prints no secret.
#
#   sh verify.sh https://<your address> [SECRETS DIRECTORY]   (default: ./m7gtw-secrets)
#
# It reads ADMIN_TOKEN and CLIENT_TOKEN from tokens.env, which
# generate-secrets.sh wrote. After a setup-token deploy, write the personal
# token the console showed at setup as ADMIN_TOKEN; CLIENT_TOKEN is optional
# there (keys are created in the console), and its check is skipped without it. It first waits until /health/ready answers, for
# at most VERIFY_WAIT seconds (default 180). Every check prints one line; the
# exit status is the number of checks that failed.
set -u
base=${1:-}
dir=${2:-m7gtw-secrets}
wait=${VERIFY_WAIT:-180}
[ -n "$base" ] || { echo "usage: sh $0 https://<your address> [secrets directory]" >&2; exit 64; }
base=${base%/}
[ -r "$dir/tokens.env" ] || { echo "$dir/tokens.env is missing: pass the directory generate-secrets.sh wrote" >&2; exit 64; }
command -v curl >/dev/null 2>&1 || { echo "curl is required" >&2; exit 64; }
admin=$(sed -n 's/^ADMIN_TOKEN=//p' "$dir/tokens.env")
client=$(sed -n 's/^CLIENT_TOKEN=//p' "$dir/tokens.env")
[ -n "$admin" ] || { echo "$dir/tokens.env lacks ADMIN_TOKEN" >&2; exit 64; }

umask 077
# A work directory that cannot be made would turn every check into "no
# answer", as if the gateway were down: stop and say so instead.
work=$(mktemp -d "${TMPDIR:-/tmp}/m7gtw-verify.XXXXXX") && [ -d "$work" ] || { echo "cannot create a work directory under ${TMPDIR:-/tmp}" >&2; exit 70; }
trap 'rm -rf "$work"' EXIT HUP INT TERM
failed=0

# Headers and bodies that carry a token go through files, never a command line.
status() { # status NAME WANT curl-arguments...
  name=$1 want=$2
  shift 2
  got=$(curl -sS -o "$work/body" -w '%{http_code}' --max-time 30 "$@" 2>"$work/err") || got="no answer ($(head -c 200 "$work/err"))"
  if [ "$got" = "$want" ]; then
    echo "ok    $name: $got"
  else
    echo "FAIL  $name: $got, want $want"
    failed=$((failed + 1))
  fi
}
login() { printf '{"token":"%s"}' "$1" > "$work/login.json"; }

# A gateway that just started is still creating its schema, and one that a
# platform stopped while idle starts on this first request: wait for it.
waited=0
until [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 30 "$base/health/ready" 2>/dev/null)" = 200 ] || [ "$waited" -ge "$wait" ]; do
  sleep 5
  waited=$((waited + 5))
done
status "/health/ready" 200 "$base/health/ready"
status "/health/live" 200 "$base/health/live"
status "/ui/ (the console)" 200 "$base/ui/"
status "/v1/models without a key" 401 "$base/v1/models"
if [ -n "$client" ]; then
  printf 'header = "Authorization: Bearer %s"\n' "$client" > "$work/client.curl"
  status "/v1/models with the client token" 200 -K "$work/client.curl" "$base/v1/models"
else
  echo "skip  /v1/models with a client token: no CLIENT_TOKEN (create a key in the console after setup)"
fi
# A well-formed token that is not the administrator's: the comparison path.
login "gw_admin_$(printf '%064d' 0)"
status "console sign-in with a wrong token" 401 -H 'Content-Type: application/json' --data-binary "@$work/login.json" "$base/api/admin/login"
login "$admin"
status "console sign-in with the administrator token" 200 -c "$work/cookies" -H 'Content-Type: application/json' --data-binary "@$work/login.json" "$base/api/admin/login"
status "/api/admin/session with the cookie" 200 -b "$work/cookies" "$base/api/admin/session"
if grep -q '"authenticated":[[:space:]]*true' "$work/body" 2>/dev/null; then
  echo "ok    the session is authenticated"
else
  echo "FAIL  the session is not authenticated"
  failed=$((failed + 1))
fi
# Netscape cookie file: the fourth field is the Secure flag.
if awk '$0 ~ /gateway_admin/ && $4 == "TRUE" {found=1} END {exit !found}' "$work/cookies" 2>/dev/null; then
  echo "note  the session cookie carries Secure"
else
  echo "note  the session cookie does not carry Secure: set GATEWAY_ADMIN_ALLOW_INSECURE_HTTP=false behind HTTPS (image 0.0.1 ignores it)"
fi
exit "$failed"
