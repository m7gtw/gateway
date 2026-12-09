# Shared by scripts/deploy-site.sh and scripts/setup-site-resources.sh
#; sourced with `.`, never run alone. It reads the deploy
# account and token, keeps the token out of the environment of everything
# but wrangler and the Cloudflare API calls, and defines:
#   wrangler ARGS...   the wrangler pinned in docs-site/package-lock.json, run
#                      from a copy of site/ (site/wrangler.toml, site/functions/)
#                      in its own container (scripts/sandbox.py wrangler)
#   cf_api METHOD PATH [BODY_FILE]   one Cloudflare API call; prints the JSON
#                      answer's `result` on success, the error messages on
#                      failure (exit 1). PATH is under /client/v4/accounts/<id>.
# The token is never printed and never placed on a command line.

# The deploy holds the Cloudflare token, so it runs from the main checkout
# recorded once outside every repository (~/.config/m7gtw-sandbox/harness,
# read by the one reader HARNESS_READER of scripts/sandbox.py) and from no
# other checkout, and its launcher is that checkout's.
recorded_main=$(python3 -I -S -c 'import os, stat, sys
p = os.path.join(os.environ.get("HOME", "/nonexistent"), ".config/m7gtw-sandbox/harness")
try:
    s = os.lstat(p)
    if not stat.S_ISREG(s.st_mode) or s.st_size > 65536:
        sys.exit(1)
    with open(p, encoding="utf-8", errors="replace") as f:
        t = f.read(65536)
except OSError:
    sys.exit(1)
r = [x.strip() for x in t.splitlines() if x.strip() and not x.strip().startswith("#")]
if not r or not all(x.startswith("/") for x in r):
    sys.exit(1)
print("\n".join(r))' | head -n 1) || recorded_main=
case "$recorded_main" in
  /*) ;;
  *) echo "cloudflare-env.sh: no main checkout recorded in ~/.config/m7gtw-sandbox/harness; record it once from the main checkout (python3 scripts/sandbox.py record-main)" >&2
     exit 2 ;;
esac
if [ "$(pwd -P)" != "$(cd "$recorded_main" 2>/dev/null && pwd -P)" ]; then
  echo "cloudflare-env.sh: the deploy runs from the recorded main checkout ($recorded_main) only, not from $(pwd -P)" >&2
  exit 2
fi
sandbox_launcher="$recorded_main/scripts/sandbox.py"
# Values already in the environment win; otherwise the two keys are read
# from .env.local at the repository root, which must be ignored by Git and
# readable by its owner only. Only these two keys are read, and the file is
# parsed, never sourced as shell.
envfile=.env.local
if [ -f "$envfile" ]; then
  if ! git check-ignore -q "$envfile"; then
    echo "cloudflare-env: $envfile is not ignored by Git; refusing to read it" >&2
    exit 2
  fi
  case "$(ls -l "$envfile")" in
    -rw-------*) ;;
    *) echo "cloudflare-env: $envfile must be readable by its owner only (chmod 600 $envfile)" >&2; exit 2 ;;
  esac
  while IFS= read -r line || [ -n "$line" ]; do
    value=${line#*=}
    value=${value%\"}; value=${value#\"}; value=${value%\'}; value=${value#\'}
    case "$line" in
      CLOUDFLARE_ACCOUNT_ID=*) [ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ] || CLOUDFLARE_ACCOUNT_ID=$value ;;
      CLOUDFLARE_PAGES_API_TOKEN=*) [ -n "${CLOUDFLARE_PAGES_API_TOKEN:-}" ] || CLOUDFLARE_PAGES_API_TOKEN=$value ;;
    esac
  done <"$envfile"
  unset line value
fi
missing=""
[ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ] || missing="$missing CLOUDFLARE_ACCOUNT_ID"
[ -n "${CLOUDFLARE_PAGES_API_TOKEN:-}" ] || missing="$missing CLOUDFLARE_PAGES_API_TOKEN"
if [ -n "$missing" ]; then
  echo "cloudflare-env: set$missing in the environment (an account ID and a Cloudflare Pages deploy token)" >&2
  exit 2
fi

# The token leaves the environment before anything else runs: the builds
# execute npm packages' code, which must not be able to read it.
pages_token=$CLOUDFLARE_PAGES_API_TOKEN
unset CLOUDFLARE_PAGES_API_TOKEN CLOUDFLARE_API_TOKEN

cf_log=$(mktemp -d)
trap 'rm -rf "$cf_log"' EXIT
: >"$cf_log/empty.env"

# wrangler is an npm package: it never runs on this machine (AGENTS.md
# rule 15). scripts/sandbox.py wrangler runs the version docs-site's lock
# pins in a container that reaches only Cloudflare's API, with the token
# alone (a file of its own, removed after), a copy of site/ and an empty
# env file instead of any local .env. A global API key or e-mail would take
# precedence over the token, so they are removed here.
wrangler() (
  CLOUDFLARE_API_TOKEN=$pages_token
  export CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID
  unset CLOUDFLARE_API_KEY CLOUDFLARE_EMAIL
  exec python3 -I -S "$sandbox_launcher" wrangler --tree "$PWD" -- "$@"
)

cf_api() (
  CLOUDFLARE_API_TOKEN=$pages_token
  export CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID
  node -e '
    const [method, path, file] = process.argv.slice(1);
    const body = file ? require("fs").readFileSync(file === "-" ? 0 : file) : undefined;
    fetch(`https://api.cloudflare.com/client/v4/accounts/${process.env.CLOUDFLARE_ACCOUNT_ID}${path}`, {
      method,
      headers: { Authorization: `Bearer ${process.env.CLOUDFLARE_API_TOKEN}`, "Content-Type": "application/json" },
      body,
    })
      .then((r) => r.json())
      .then((d) => {
        if (!d.success) {
          console.error((d.errors || []).map((e) => `${e.code}: ${e.message}`).join("; ") || "refused");
          process.exit(1);
        }
        process.stdout.write(JSON.stringify(d.result ?? null));
      })
      .catch((e) => {
        console.error(e.message);
        process.exit(1);
      });
  ' "$@"
)
