#!/usr/bin/env bash
# Generate a patch in an empty caller-owned directory or verify the three
# record components plus the complete set of feature posts against a commit.
set -euo pipefail
mode=${1:?generate or verify}; base=${2:?trusted base SHA}; head=${3:?record head SHA}; out=${4:?empty destination}
repo=m7gtw/gateway
[[ "$mode" == generate || "$mode" == verify ]]
[[ "$base" =~ ^[a-f0-9]{40}$ && "$head" =~ ^[a-f0-9]{40}$ && "$(git rev-parse HEAD)" == "$base" ]]
mkdir "$out"; out=$(cd "$out" && pwd)
api(){ gh api --method GET "repos/$repo/$1" "${@:2}"; }
version=$(git show "$base:release/next-version")
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
tag=v$version
post=site/landing/src/content/blog/en/m7gtw-${version//./-}.md
ref=$(api "git/ref/tags/$tag" | jq -cer --arg name "refs/tags/$tag" 'select(.ref==$name)|.object')
root_oid=$(jq -er '.sha|select(test("^[0-9a-f]{40}$"))' <<<"$ref")
[[ "$(git rev-parse "refs/tags/$tag")" == "$root_oid" ]]
source_sha=$(git rev-parse "refs/tags/$tag^{commit}")
[[ "$(git show "$source_sha:release/next-version")" == "$version" ]]
git merge-base --is-ancestor "$source_sha" "$base"
# Identify the merged internal candidate PR by its source and protected target,
# independently of its branch name. The tag's release.yml already enforced
# its gates. This record links the published page back to that successful CI.
api "commits/$source_sha/pulls" -f per_page=100 > "$out/prs.json"
branch=$(jq -er --arg r "$repo" --arg sha "$source_sha" --arg line "release/${version%.*}" '
 select(length<100)|[.[]|select(.state=="closed" and .merged_at!=null and .base.repo.full_name==$r and (.base.ref=="main" or .base.ref==$line) and .head.repo.full_name==$r and .head.sha==$sha)]|select(length==1)|.[0].head.ref|select(type=="string" and length>0)' "$out/prs.json")
find_run(){
 local workflow=$1 event=$2 line=$3
 api "actions/workflows/$workflow/runs" -f event="$event" -f branch="$line" -f head_sha="$source_sha" -f per_page=100 |
 jq -er --arg repo "$repo" --arg p ".github/workflows/$workflow" --arg sha "$source_sha" --arg event "$event" --arg branch "$line" '
 select(.total_count==(.workflow_runs|length))|[.workflow_runs[]|select(.repository.full_name==$repo and .head_repository.full_name==$repo and .event==$event and .path==$p and .head_sha==$sha and .head_branch==$branch)]|max_by(.id)|select(.status=="completed" and .conclusion=="success" and .id>0 and .run_attempt>=1 and .run_attempt<=20)|[.id,.run_attempt]|@tsv'
}
IFS=$'\t' read -r run attempt < <(find_run release.yml push "$tag")
IFS=$'\t' read -r ci ci_attempt < <(find_run ci.yml pull_request "$branch")
api "actions/runs/$run/artifacts" -f per_page=100 > "$out/artifacts.json"
IFS=$'\t' read -r artifact hash created < <(jq -er --argjson id "$run" --arg sha "$source_sha" '
 select(.total_count==(.artifacts|length))|[.artifacts[]|select(.name=="release-record" and .expired==false)]|select(length==1)|.[0]|
 select(.id>0 and .size_in_bytes>0 and .size_in_bytes<=2097152 and .workflow_run.id==$id and .workflow_run.head_sha==$sha)|
 [.id,(.digest|select(test("^sha256:[a-f0-9]{64}$"))),.created_at]|@tsv' "$out/artifacts.json")
# GitHub's artifacts endpoint covers all attempts. Bind the ZIP to an actual
# successful protected publish job in its creation window, also on page-only retries.
owned=0
for ((n=attempt;n>0;n--));do
 jobs="$out/jobs-$n.json"
 api "actions/runs/$run/attempts/$n/jobs" -f per_page=100 > "$jobs"
 count=$(jq -er --argjson run "$run" --argjson attempt "$n" --arg created "$created" '
 def stamp: sub("\\.[0-9]+Z$";"Z")|fromdateiso8601;
 select(.total_count==(.jobs|length))|[.jobs[]|select(.run_id==$run and .run_attempt==$attempt and .name=="Push to GHCR (private), record the digest" and .status=="completed" and .conclusion=="success" and ((.started_at|stamp)<=($created|stamp)) and ((.completed_at|stamp)>=($created|stamp)))]|length' "$jobs")
 owned=$((owned+count))
done
(( owned == 1 ))
api "actions/artifacts/$artifact/zip" > "$out/record.zip"
api "releases/tags/$tag" > "$out/page.json"
GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -o "$out/record-tool" ./scripts/release-record
GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -o "$out/content-tool" ./scripts/check-release-content
args=("$version" "$out/record.zip" "$out/page.json" "$hash" "$source_sha" "$run" "$ci")
"$out/record-tool" "${args[@]}" section > "$out/section"
"$out/record-tool" "${args[@]}" footer > "$out/footer"
# Never overwrite independent edits made since the tag. Generated files are
# built in a private detached worktree. The executables come from the trusted
# base above; this step does not execute a program from the proposed record.
git diff --quiet "$source_sha" "$base" -- CHANGELOG.md RELEASED.md scripts/release-content-baseline.json site/landing/src/content/blog/en
git worktree add --quiet --detach "$out/tagged" "$source_sha"
trap 'git worktree remove --force "$out/tagged" >/dev/null' EXIT
(
 cd "$out/tagged"
 unset GH_TOKEN GITHUB_TOKEN
 "$out/content-tool" publish-posts "$version" >&2
 "$out/content-tool" --record-baseline >&2
 [[ -f "$post" && ! -L "$post" && ! -L RELEASED.md && -f RELEASED.md ]]
 printf '\n' >> "$post"; cat "$out/footer" >> "$post"
 if grep -Fq "## $version (" RELEASED.md; then exit 1; fi
 awk -v section="$out/section" '/^## / && !inserted {while ((getline line < section)>0) print line; close(section); inserted=1} {print} END {if (!inserted) exit 1}' RELEASED.md > "$out/history"
 cat "$out/history" > RELEASED.md
 "$out/content-tool" >&2
 git add -- RELEASED.md scripts/release-content-baseline.json site/landing/src/content/blog/en
 git diff --cached --no-renames --name-only -z > "$out/paths"
 git diff --cached --binary > "$out/record.patch"
)
if [[ "$mode" == verify ]];then
 scripts/release-record/shape.sh "$base" "$head"
 git diff --no-renames --name-only -z "$base" "$head" > "$out/proposed-paths"
 cmp "$out/paths" "$out/proposed-paths"
 while IFS= read -r -d '' path;do
   [[ "$(git ls-tree "$head" -- "$path" | cut -d' ' -f1)" == 100644 ]]
   git show "$head:$path" | cmp - "$out/tagged/$path"
 done < "$out/paths"
fi
[[ "$(find_run release.yml push "$tag")" == "$run"$'\t'"$attempt" && "$(find_run ci.yml pull_request "$branch")" == "$ci"$'\t'"$ci_attempt" ]]
[[ "$(api "git/ref/tags/$tag" | jq -er .object.sha)" == "$root_oid" ]]
jq -n --arg tag "$tag" --arg sha "$source_sha" --argjson run "$run" --argjson attempt "$attempt" --argjson ci "$ci" --argjson artifact "$artifact" --arg digest "$hash" '{tag:$tag,source_sha:$sha,release_run_id:$run,release_attempt:$attempt,candidate_ci_id:$ci,record_artifact_id:$artifact,record_artifact_digest:$digest}' > "$out/receipt.json"
