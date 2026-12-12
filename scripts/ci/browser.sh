#!/bin/sh
# Jobs that drive a real browser (Playwright), one of N parts each:
#   console K/N  the console's browser suite (web/tests/browser)
#   site K/N     the documentation site's, the landing's and the blog's specs
#                (web/tests/docs-site), against the site built as the deploy
#                builds it, in Chromium and WebKit
# The workflow installs the browsers first; nothing here downloads.
. "$(dirname "$0")/lib.sh"
suite=${1:?usage: browser.sh console|site K/N}
shard=${2:?usage: browser.sh console|site K/N}
ci_services release "$@"
ci_console
PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:-$PWD/web/.playwright-browsers}"
export PLAYWRIGHT_BROWSERS_PATH
case "$suite" in
console)
  node web/scripts/check-browser.mjs
  npm --prefix web run test:browser -- --shard="$shard"
  ;;
site)
  node web/scripts/check-browser.mjs chromium webkit
  sh scripts/build-site.sh --offline
  # A free loopback port of its own, so two runs never meet on the default.
  DOCS_HOSTED_PORT=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  export DOCS_HOSTED_PORT
  npm --prefix web run test:docs-hosted -- --shard="$shard"
  ;;
*) echo 'usage: browser.sh console|site K/N' >&2; exit 2 ;;
esac
