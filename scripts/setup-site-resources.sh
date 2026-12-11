#!/bin/sh
# One-time setup of the Cloudflare resources behind /api/ on m7gtw.com
#, with the Cloudflare Pages deploy token. Safe to run again:
# each step finds what exists and moves on.
#
#   scripts/setup-site-resources.sh [--rotate-turnstile]
#
#   1. D1 database m7gtw-site: created when missing; its ID must match
#      site/wrangler.toml. Migrations are applied by the site deploy (.github/workflows/deploy-site.yml).
#   2. Turnstile widget m7gtw-site (managed, for m7gtw.com and
#      m7gtw.pages.dev): created when missing. Its secret goes straight from
#      the API answer into the Pages project's secret store as
#      TURNSTILE_SECRET, for production and preview, inside one process: it
#      is never printed, written to a file or placed in this shell. The site
#      key, which is public, is printed so it can be committed in
#      site/landing/src/config.ts. --rotate-turnstile issues a new secret
#      (the old one keeps working for Cloudflare's grace period, so a deploy
#      right after puts the new one in force without a gap) and stores it
#      the same way.
#   3. IP_HASH_KEY: 32 random bytes, generated inside the same kind of
#      process and stored as a Pages secret when the project has none.
set -eu
cd "$(dirname "$0")/.."
rotate=""
for arg in "$@"; do
  case "$arg" in
    --rotate-turnstile) rotate=1 ;;
    *) echo 'usage: scripts/setup-site-resources.sh [--rotate-turnstile]' >&2; exit 2 ;;
  esac
done
. scripts/cloudflare-env.sh
project=m7gtw
database=m7gtw-site
widget=m7gtw-site

# 1. D1.
wrangler d1 list --json >"$cf_log/d1" 2>"$cf_log/d1.err" || { cat "$cf_log/d1.err" >&2; exit 1; }
id=$(node -e 'const l=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8"));const d=l.find((x)=>x.name===process.argv[2]);process.stdout.write(d?d.uuid:"")' "$cf_log/d1" "$database")
if [ -z "$id" ]; then
  wrangler d1 create "$database" >"$cf_log/d1c" 2>&1 || { cat "$cf_log/d1c" >&2; exit 1; }
  id=$(grep -Eo '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' "$cf_log/d1c" | head -n 1)
  echo "setup-site-resources: created D1 database $database ($id)"
fi
if ! grep -q "database_id = \"$id\"" site/wrangler.toml; then
  echo "setup-site-resources: site/wrangler.toml must name database_id = \"$id\"" >&2
  exit 1
fi
echo "D1 database: $database $id"

# 2 and 3 run in one Node process that holds the token, the Turnstile
# secret and the hash key in memory only.
CLOUDFLARE_API_TOKEN=$pages_token CLOUDFLARE_ACCOUNT_ID=$CLOUDFLARE_ACCOUNT_ID ROTATE=$rotate PROJECT=$project WIDGET=$widget node -e '
  const { CLOUDFLARE_API_TOKEN: token, CLOUDFLARE_ACCOUNT_ID: account, ROTATE, PROJECT, WIDGET } = process.env;
  const api = async (method, path, body) => {
    const r = await fetch(`https://api.cloudflare.com/client/v4/accounts/${account}${path}`, {
      method,
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      body: body ? JSON.stringify(body) : undefined,
    });
    const d = await r.json();
    if (!d.success) throw new Error(`${method} ${path.split("?")[0]}: ${(d.errors || []).map((e) => `${e.code} ${e.message}`).join("; ")}`);
    return d.result;
  };
  const setSecret = async (name, value) => {
    const env = { [name]: { type: "secret_text", value } };
    await api("PATCH", `/pages/projects/${PROJECT}`, { deployment_configs: { production: { env_vars: env }, preview: { env_vars: env } } });
  };
  (async () => {
    const project = await api("GET", `/pages/projects/${PROJECT}`);
    const has = (name) => ["production", "preview"].every((e) => project.deployment_configs?.[e]?.env_vars?.[name]);
    const widgets = await api("GET", "/challenges/widgets?per_page=50");
    let w = widgets.find((x) => x.name === WIDGET);
    if (!w) {
      w = await api("POST", "/challenges/widgets", { name: WIDGET, domains: ["m7gtw.com", "m7gtw.pages.dev"], mode: "managed", region: "world" });
      await setSecret("TURNSTILE_SECRET", w.secret);
      console.log("Turnstile widget: created; secret stored in the Pages project (production and preview)");
    } else if (ROTATE || !has("TURNSTILE_SECRET")) {
      const r = await api("POST", `/challenges/widgets/${w.sitekey}/rotate_secret`, { invalidate_immediately: false });
      await setSecret("TURNSTILE_SECRET", r.secret);
      console.log("Turnstile widget: secret rotated and stored in the Pages project (production and preview); the old secret keeps working for a grace period: deploy now (rerun the Deploy the site workflow) so the new one takes effect");
    } else console.log("Turnstile widget: exists; its secret is already in the Pages project");
    console.log(`Turnstile site key (public): ${w.sitekey}`);
    if (!has("IP_HASH_KEY")) {
      await setSecret("IP_HASH_KEY", require("crypto").randomBytes(32).toString("base64url"));
      console.log("IP_HASH_KEY: generated and stored in the Pages project (production and preview)");
    } else console.log("IP_HASH_KEY: already in the Pages project");
  })().catch((e) => {
    console.error(`setup-site-resources: ${e.message}`);
    process.exit(1);
  });
'
