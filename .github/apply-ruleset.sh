#!/bin/sh
# The public repository's rule for main: it advances only to a commit whose
# four CI checks passed, for everyone, administrators included
# (.github/ruleset.json: no bypass actor; the checks must come
# from GitHub Actions). PREPARED, NOT APPLIED: nothing calls this script, and
# without --apply it only prints what it would send.
#
#   .github/apply-ruleset.sh            what would change
#   .github/apply-ruleset.sh --apply    create or update the rule
#
# Idempotent: a ruleset of the same name is updated in place, and a second
# run with nothing to change says so and writes nothing. It needs the GitHub
# CLI signed in as an administrator of the repository; it reads no token
# itself. docs/ci.md (the public repository's main advances only on green)
# has the order to apply it in: the export by pull request first, this last.
set -eu
cd "$(dirname "$0")/.."
repository=${M7GTW_PUBLIC_REPOSITORY:-m7gtw/gateway}
rules=.github/ruleset.json
apply=0
case "${1:-}" in
  '') ;;
  --apply) apply=1 ;;
  *) echo 'usage: .github/apply-ruleset.sh [--apply]' >&2; exit 2 ;;
esac
name=$(python3 -I -c 'import json, sys; print(json.load(open(sys.argv[1]))["name"])' "$rules")
existing=$(gh api "repos/$repository/rulesets" --paginate --jq ".[] | select(.name == \"$name\") | .id")
if [ -n "$existing" ]; then
  current=$(gh api "repos/$repository/rulesets/$existing")
  # Compare what this file decides: enforcement, bypass, conditions, rules.
  if python3 -I -c 'import json, sys
want, have = json.load(open(sys.argv[1])), json.loads(sys.argv[2])
def rules(value):
    return sorted(json.dumps({"type": r["type"], "parameters": r.get("parameters")}, sort_keys=True) for r in value["rules"])
same = (all(want[k] == have.get(k) for k in ("name", "target", "enforcement", "conditions"))
        and (have.get("bypass_actors") or []) == want["bypass_actors"] and rules(want) == rules(have))
sys.exit(0 if same else 1)' "$rules" "$current"; then
    echo "ruleset '$name' of $repository already matches $rules; nothing to change"
    exit 0
  fi
  echo "ruleset '$name' of $repository differs from $rules: it would be updated (id $existing)"
  if [ "$apply" = 1 ]; then
    gh api --method PUT "repos/$repository/rulesets/$existing" --input "$rules" --jq '"updated ruleset \(.id): \(.name), enforcement \(.enforcement)"'
  fi
else
  echo "$repository has no ruleset '$name': it would be created from $rules"
  if [ "$apply" = 1 ]; then
    gh api --method POST "repos/$repository/rulesets" --input "$rules" --jq '"created ruleset \(.id): \(.name), enforcement \(.enforcement)"'
  fi
fi
if [ "$apply" != 1 ]; then
  echo 'nothing was sent; run with --apply to send it'
fi
