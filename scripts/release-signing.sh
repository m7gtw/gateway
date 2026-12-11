#!/bin/sh
# Shared by scripts/sign-release-image.sh and scripts/sign-release-assets.sh
# (sourced, never run): the keyless signing configuration and the retry
# around every call that writes to Sigstore.
#
# Rekor v2. Sigstore's default signing configuration still names the
# original transparency log (Rekor v1, rekor.sigstore.dev); on 2026-12-11
# its uploads failed for hours and stopped a release at the signature.
# `--with-default-rekor-v2` keeps every other default service (Fulcio, the
# OIDC provider, the timestamp authority) and logs to the current Rekor v2
# shard, whose key is in Sigstore's trusted root, so cosign 2.6.0 or 3.0.1
# and later verify the signatures with no extra setting. Rekor v2 returns no
# signed entry timestamp; the timestamp authority signs the time instead.
#
# The retry. A Sigstore service that fails for a moment should not stop a
# release: each write is tried up to SIGN_ATTEMPTS times (default 6), waiting
# SIGN_RETRY_DELAY seconds (default 10) and doubling the wait, about five
# minutes at most with the defaults. A retried signature that had in fact
# been written adds a second signature of the same digest by the same
# identity, which verifies the same way.

# keyless_signing_config FILE: writes the Rekor v2 signing configuration.
keyless_signing_config() {
  with_retries cosign signing-config create --with-default-rekor-v2 --out "$1" >/dev/null
}

# with_retries COMMAND...: runs it until it succeeds, SIGN_ATTEMPTS times at
# most; the last failure's status is returned.
with_retries() {
  attempts=${SIGN_ATTEMPTS:-6}
  delay=${SIGN_RETRY_DELAY:-10}
  case "$attempts" in ''|*[!0-9]*|0) echo "SIGN_ATTEMPTS must be a whole number from 1" >&2; return 2 ;; esac
  case "$delay" in ''|*[!0-9]*) echo "SIGN_RETRY_DELAY must be a whole number of seconds" >&2; return 2 ;; esac
  attempt=1
  while :; do
    if "$@"; then return 0; else status=$?; fi
    if [ "$attempt" -ge "$attempts" ]; then
      echo "cosign $2 failed $attempts times; giving up" >&2
      return "$status"
    fi
    echo "cosign $2 failed (attempt $attempt of $attempts); trying again in ${delay}s" >&2
    sleep "$delay"
    attempt=$((attempt + 1))
    delay=$((delay * 2))
  done
}
