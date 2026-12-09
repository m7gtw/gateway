#!/bin/sh
# Publish https://m7gtw.com to Cloudflare Pages from this checkout: the landing pages, the docs at /docs and the Pages Functions at
# /api/, in one deployment of the project "m7gtw". The public repository's CI
# deploys the same way (.github/workflows/deploy-site.yml); this script stays
# only until that deploy is proven, then it is removed (docs/ci.md, deploying
# the site from CI).
#
#   scripts/deploy-site.sh [--preview] [--offline] [--full]
#   (CLOUDFLARE_ACCOUNT_ID and CLOUDFLARE_PAGES_API_TOKEN from the environment
#   or from .env.local at the repository root; never on the command line)
#
#   (no flag)   production: branch main, served at https://m7gtw.com
#   --preview   branch "preview": prints only the *.pages.dev address
#   --offline   install docs-site and site/landing from the local npm cache
#               (the deploy itself still needs the network)
#   --full      deploy even when nothing changed since the recorded deploy
#               (to recover from drift; Pages still uploads only new files)
#
# In order: build (scripts/build-site.sh, every offline check), create the
# Pages project on first use, apply the D1 migrations, load the m7 ai index
# when its content changed, then deploy site/dist with site/functions only
# when something changed since this branch's last deploy (rule 9:
# scripts/site-deploy-diff.py prints what was added, changed and removed; a
# run with nothing changed uploads nothing). The record of the last deploy is
# kept per branch in the repository's Git directory, shared by its worktrees.
# The one-time resources (D1, Turnstile, the two secrets) come from
# scripts/setup-site-resources.sh.
set -eu
cd "$(dirname "$0")/.."
project=m7gtw
database=m7gtw-site
branch=main
environment=production
preview=""
offline=""
full=""
for arg in "$@"; do
  case "$arg" in
    --preview) preview=1; branch=preview; environment=preview ;;
    --offline) offline="--offline" ;;
    --full) full="--full" ;;
    *) echo 'usage: scripts/deploy-site.sh [--preview] [--offline] [--full]' >&2; exit 2 ;;
  esac
done
. scripts/cloudflare-env.sh
log=$cf_log

# The build runs in the isolated runner (scripts/sandbox.py site: nothing of
# the site's packages runs on this machine, AGENTS.md rule 15), always from
# the npm cache its fetch phase filled, so --offline changes nothing here;
# only the upload below runs here, with the Cloudflare token. The build's own
# output stays out of a preview run, which prints one address.
: "$offline"
if [ -n "$preview" ]; then
  if ! python3 -I -S "$sandbox_launcher" site --tree "$PWD" >"$log/build" 2>&1; then
    tail -n 40 "$log/build" >&2
    exit 1
  fi
else
  python3 -I -S "$sandbox_launcher" site --tree "$PWD"
fi

# Create the project the first time; afterwards this finds it and moves on.
if ! wrangler pages project list --json >"$log/projects" 2>"$log/projects.err"; then
  cat "$log/projects.err" >&2
  echo "deploy-site: could not list the Pages projects; check the account ID and that the token has Cloudflare Pages: Edit" >&2
  exit 1
fi
found=0
node -e '
  let list;
  try {
    list = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"));
  } catch {
    process.exit(2);
  }
  if (!Array.isArray(list)) process.exit(2);
  const names = list.map((p) => p.name ?? p["Project Name"]);
  process.exit(names.includes(process.argv[2]) ? 0 : 1);
' "$log/projects" "$project" || found=$?
if [ "$found" -ge 2 ]; then
  echo "deploy-site: wrangler answered the project list with something that is not a JSON list" >&2
  exit 1
fi
if [ "$found" -eq 1 ]; then
  # Created through the Pages API, not `wrangler pages project create`:
  # wrangler 4.161 makes a new project in the Workers model, whose deploy
  # wants another configuration and a Workers permission the token does not
  # have. An existing Pages project keeps the classic direct upload.
  printf '{"name":"%s","production_branch":"main"}' "$project" >"$log/create.json"
  if ! cf_api POST /pages/projects "$log/create.json" >/dev/null 2>"$log/create"; then
    cat "$log/create" >&2
    exit 1
  fi
  [ -n "$preview" ] || echo "deploy-site: created the Pages project $project (production branch main)"
fi

# The D1 database: migrations, then the knowledge index when its hash changed. Previews
# share the production database (one D1 for both environments), so only a
# production run changes it: a preview never migrates it or swaps the index
# production answers from.
if [ -z "$preview" ]; then
  if ! wrangler d1 migrations apply "$database" --remote >"$log/migrate" 2>&1; then
    cat "$log/migrate" >&2
    exit 1
  fi
  want=$(cat site/build/knowledge.hash)
  # It comes from the site build (the runner): a hex digest or nothing is
  # printed or sent on.
  case "$want" in
    '' | *[!0-9a-f]*) echo "deploy-site: site/build/knowledge.hash is not a hex digest; nothing was deployed" >&2; exit 1 ;;
  esac
  wrangler d1 execute "$database" --remote --json --command "SELECT value FROM kb_meta WHERE key = 'hash'" >"$log/hash" 2>"$log/hash.err" || { cat "$log/hash.err" >&2; exit 1; }
  have=$(node -e 'try{const d=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8"));process.stdout.write(d[0].results[0]?.value||"")}catch{}' "$log/hash")
  if [ "$have" != "$want" ]; then
    # Only the sections that changed (site/scripts/kb-diff.mjs): a full
    # reload rewrites every FTS5 row and its shadow tables, and on
    # 2026-11-28 the day's deploys used 79% of the free plan's 100,000 rows
    # written per day that way.
    wrangler d1 execute "$database" --remote --json --command "SELECT rowid, h FROM kb_section" >"$log/sections" 2>"$log/sections.err" || { cat "$log/sections.err" >&2; exit 1; }
    wrangler d1 execute "$database" --remote --json --command "SELECT count(*) AS n FROM kb" >"$log/count" 2>"$log/count.err" || { cat "$log/count.err" >&2; exit 1; }
    # In a runner container with no network (AGENTS.md rule 15).
    python3 -I -S "$sandbox_launcher" kbdiff --tree "$PWD" -- site/build/knowledge.json "$log/sections" "$log/count" site/build/knowledge-diff.sql
    if [ -s site/build/knowledge-diff.sql ]; then
      if ! wrangler d1 execute "$database" --remote --file build/knowledge-diff.sql --yes >"$log/kb" 2>&1; then
        cat "$log/kb" >&2
        exit 1
      fi
    fi
    echo "deploy-site: m7 ai index now at $want"
  fi
fi

# Only what changed (rule 9). The live deployment of this branch is read
# first: when it is not the one recorded, the record is stale (a deploy from
# elsewhere, or none yet) and everything is deployed once.
state="$(git rev-parse --path-format=absolute --git-common-dir)/m7gtw-site-deploy/$branch.json"
if ! wrangler pages deployment list --project-name "$project" --environment "$environment" --json >"$log/deployments" 2>"$log/deployments.err"; then
  cat "$log/deployments.err" >&2
  echo "deploy-site: could not list the deployments of $project; nothing was deployed" >&2
  exit 1
fi
if ! live=$(node -e '
  const list = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"));
  if (!Array.isArray(list)) process.exit(2);
  const hit = list.find((d) => d.Branch === process.argv[2]);
  process.stdout.write(hit ? String(hit.Deployment) : "");
' "$log/deployments" "$branch" 2>/dev/null); then
  echo "deploy-site: wrangler answered the deployment list with something that is not a JSON list; nothing was deployed" >&2
  exit 1
fi
planned=0
# shellcheck disable=SC2086 # $full is one optional flag
python3 scripts/site-deploy-diff.py plan --state "$state" --live "$live" --out "$log/manifest.json" $full >"$log/plan" || planned=$?
if [ "$planned" -eq 3 ]; then
  if [ -n "$preview" ]; then echo "$live"; else cat "$log/plan"; fi
  exit 0
fi
if [ "$planned" -ne 0 ]; then
  cat "$log/plan" >&2
  exit 1
fi
[ -n "$preview" ] || cat "$log/plan"

if ! wrangler pages deploy dist --project-name "$project" --branch "$branch" >"$log/deploy" 2>&1; then
  cat "$log/deploy" >&2
  echo "deploy-site: the deploy failed; the record of the last deploy is unchanged" >&2
  exit 1
fi
[ -n "$preview" ] || cat "$log/deploy"
url=$(grep -Eo "https://[A-Za-z0-9.-]+\.pages\.dev" "$log/deploy" | head -n 1)
if [ -z "$url" ]; then
  cat "$log/deploy" >&2
  echo "deploy-site: the deploy finished without a pages.dev address" >&2
  exit 1
fi
commit=$(git rev-parse HEAD)
[ -z "$(git status --porcelain)" ] || commit="$commit+uncommitted"
python3 scripts/site-deploy-diff.py record --state "$state" --manifest "$log/manifest.json" --url "$url" --commit "$commit"
if [ -n "$preview" ]; then echo "$url"; else echo "deploy-site: deployed $commit as $url"; fi
