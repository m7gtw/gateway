#!/usr/bin/env bash
# Generate or verify the signed release record and baseline in a private worktree.
set -euo pipefail
mode=${1:?generate or verify}; base=${2:?trusted base SHA}; head=${3:?record head SHA}; out=${4:?empty destination}
repo=m7gtw/gateway
maintenance=false
case "$mode" in
 generate|verify) ;;
 generate-release-line|verify-release-line) maintenance=true; mode=${mode%-release-line};;
 *) exit 2;;
esac
[[ "$base" =~ ^[a-f0-9]{40}$ && "$head" =~ ^[a-f0-9]{40}$ && "$(git rev-parse HEAD)" == "$base" ]]
mkdir "$out"; out=$(cd "$out" && pwd)
api(){ gh api --method GET "repos/$repo/$1" "${@:2}"; }
version=$(git show "$base:release/next-version")
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
tag=v$version
ref=$(api "git/ref/tags/$tag" | jq -cer --arg name "refs/tags/$tag" 'select(.ref==$name)|.object')
root_oid=$(jq -er '.sha|select(test("^[0-9a-f]{40}$"))' <<<"$ref")
[[ "$(git rev-parse "refs/tags/$tag")" == "$root_oid" ]]
source_sha=$(git rev-parse "refs/tags/$tag^{commit}")
[[ "$(git show "$source_sha:release/next-version")" == "$version" ]]
git merge-base --is-ancestor "$source_sha" "$base"
# Reuse the release gate's exact PR, base, run, attempt and matrix contract.
parent=$(git show -s --format=%P "$source_sha")
[[ "$parent" =~ ^[a-f0-9]{40}$ ]]
branches=()
for target in main "release/${version%.*}"; do
  if git show-ref --verify --quiet "refs/remotes/origin/$target" && git merge-base --is-ancestor "$source_sha" "refs/remotes/origin/$target"; then branches+=("$target"); fi
done
((${#branches[@]} > 0))
targets=$(IFS=,; echo "${branches[*]}")
# The verifier runs from the protected base. A newer job inventory cannot
# retrospectively approve a release governed by a different one.
git diff --quiet "$source_sha" "$base" -- scripts/check-integrated-ci
GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -o "$out/candidate-tool" ./scripts/check-integrated-ci
candidate(){ GITHUB_STEP_SUMMARY= "$out/candidate-tool" candidate --repository "$repo" --sha "$source_sha" --base "$parent" --branches "$targets" "$@" >&2; }
candidate --github-output "$out/candidate-run"
ci_receipt=$(sed -n 's/^receipt=//p' "$out/candidate-run")
[[ "$ci_receipt" =~ ^[1-9][0-9]*/[1-9][0-9]*$ ]]
ci=${ci_receipt%/*}
build_record(){
  api "actions/runs/$ci/artifacts" -f per_page=100 | jq -er --argjson id "$ci" --arg sha "$source_sha" '
    select(.total_count==(.artifacts|length))|[.artifacts[]|select(.name=="release-build-record")]|select(length==1)|.[0]|
    select(.expired==false and .size_in_bytes>0 and .workflow_run.id==$id and .workflow_run.head_sha==$sha)|
    [(.id|select(.>0)),(.digest|select(test("^sha256:[a-f0-9]{64}$"))),(.created_at|sub("\\.[0-9]+Z$";"Z")|fromdateiso8601)]|@tsv'
}
IFS=$'\t' read -r build_id build_hash build_time < <(build_record)
find_run(){
 local workflow=$1 event=$2 line=$3
 api "actions/workflows/$workflow/runs" -f event="$event" -f branch="$line" -f head_sha="$source_sha" -f per_page=100 |
 jq -er --arg repo "$repo" --arg p ".github/workflows/$workflow" --arg sha "$source_sha" --arg event "$event" --arg branch "$line" '
 select(.total_count==(.workflow_runs|length))|[.workflow_runs[]|select(.repository.full_name==$repo and .head_repository.full_name==$repo and .event==$event and .path==$p and .head_sha==$sha and .head_branch==$branch)]|max_by(.id)|select(.status=="completed" and .conclusion=="success" and .id>0 and .run_attempt>=1 and .run_attempt<=20)|[.id,.run_attempt]|@tsv'
}
deployed_site(){
 local site_run site_attempt art url
 IFS=$'\t' read -r site_run site_attempt < <(find_run deploy-site.yml push main) || return 1
 # The candidate CI must own this exact same-SHA site, and the immutable
 # artifact ID must appear in the trusted deploy job's successful final step.
 art=$(api "actions/runs/$ci/artifacts" -f per_page=100 | jq -er --argjson ci "$ci" --arg sha "$source_sha" '
   select(.total_count==(.artifacts|length)) | [.artifacts[] | select(.name|test("^checked-site-pr-[1-9][0-9]*-"+$sha+"$"))] | select(length==1) | .[0] |
   select(.workflow_run.id==$ci and .workflow_run.head_sha==$sha and .size_in_bytes>0 and (.digest|test("^sha256:[a-f0-9]{64}$"))) | .id | select(.>0)') || return 1
 url=$(api "actions/runs/$site_run/attempts/$site_attempt/jobs" -f per_page=100 | jq -er --argjson run "$site_run" --argjson attempt "$site_attempt" --arg prefix "Published site from run $ci artifact $art to " '
   select(.total_count==(.jobs|length)) | [.jobs[]|select(.run_id==$run and .run_attempt==$attempt and .conclusion=="success" and .name=="Deploy to Cloudflare Pages")]|select(length==1)|.[0]|
   [.steps[]|select(.conclusion=="success" and (.name|startswith($prefix)))|.name|ltrimstr($prefix)]|select(length==1)|.[0]|select(test("^https://[a-f0-9]+[.]m7gtw[.]pages[.]dev$"))') || return 1
 printf '%s\t%s\t%s\t%s\n' "$site_run" "$site_attempt" "$art" "$url"
}
if [[ "$maintenance" == true ]]; then
 # A maintenance-only commit has no deployment on main. Ordinary maintenance
 # CI can record the signed release, but cannot issue a site-reuse receipt.
 [[ "$targets" == "release/${version%.*}" ]]
 site_run=null; site_attempt=null; site_art=null; deployment=
else
 [[ ",$targets," == *,main,* ]]
 IFS=$'\t' read -r site_run site_attempt site_art deployment < <(deployed_site)
fi
IFS=$'\t' read -r run attempt < <(find_run release.yml push "$tag")
api "actions/runs/$run/artifacts" -f per_page=100 > "$out/artifacts.json"
IFS=$'\t' read -r artifact hash created < <(jq -er --argjson id "$run" --arg sha "$source_sha" '
 select(.total_count==(.artifacts|length))|[.artifacts[]|select(.name=="release-record" and .expired==false)]|select(length==1)|.[0]|
 select(.id>0 and .size_in_bytes>0 and .size_in_bytes<=2097152 and .workflow_run.id==$id and .workflow_run.head_sha==$sha)|
 [.id,(.digest|select(test("^sha256:[a-f0-9]{64}$"))),.created_at]|@tsv' "$out/artifacts.json")
# GitHub's artifacts endpoint covers all attempts. Bind the ZIP to an actual
# successful protected publish job in its creation window, also on page-only retries.
owned=0; first_evidence=0
for ((n=attempt;n>0;n--));do
 jobs="$out/jobs-$n.json"
 api "actions/runs/$run/attempts/$n/jobs" -f per_page=100 > "$jobs"
 count=$(jq -er --argjson run "$run" --argjson attempt "$n" --arg created "$created" '
 def stamp: sub("\\.[0-9]+Z$";"Z")|fromdateiso8601;
 select(.total_count==(.jobs|length))|[.jobs[]|select(.run_id==$run and .run_attempt==$attempt and .name=="Push to GHCR (private), record the digest" and .status=="completed" and .conclusion=="success" and ((.started_at|stamp)<=($created|stamp)) and ((.completed_at|stamp)>=($created|stamp)))]|length' "$jobs")
 owned=$((owned+count))
 when=$(jq -er --argjson run "$run" --argjson attempt "$n" '
   [.jobs[]|select(.run_id==$run and .run_attempt==$attempt and .name=="The candidate qualified this commit" and .status=="completed" and .conclusion=="success")|.started_at|sub("\\.[0-9]+Z$";"Z")|fromdateiso8601]|min//0' "$jobs")
 if ((when>0 && (first_evidence==0 || when<first_evidence))); then first_evidence=$when; fi
done
(( owned == 1 && first_evidence>0 && build_time<first_evidence ))
# The protected evidence job resolved the newest complete PR attempt and its
# named immutable artifact. An attempt or replacement published later cannot
# retroactively become the origin of this release's build.
qualified_at=$(api "actions/runs/$ci/attempts/${ci_receipt#*/}" | jq -er --argjson id "$ci" --argjson attempt "${ci_receipt#*/}" --arg h "$source_sha" --arg repo "$repo" '
 select(.id==$id and .run_attempt==$attempt and .event=="pull_request" and .path==".github/workflows/ci.yml" and .head_sha==$h and .repository.full_name==$repo and .head_repository.full_name==$repo and .conclusion=="success" and .status=="completed")|.updated_at|sub("\\.[0-9]+Z$";"Z")|fromdateiso8601')
(( qualified_at<first_evidence ))
api "actions/artifacts/$artifact/zip" > "$out/record.zip"
api "releases/tags/$tag" > "$out/page.json"
GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -o "$out/record-tool" ./scripts/release-record
GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -o "$out/content-tool" ./scripts/check-release-content
args=("$version" "$out/record.zip" "$out/page.json" "$hash" "$source_sha" "$run" "$ci")
"$out/record-tool" "${args[@]}" section > "$out/section"
# Never overwrite independent edits made since the tag. Generated files are
# built in a private detached worktree. The executables come from the trusted
# base above; this step does not execute a program from the proposed record.
[[ "$(git rev-parse "$source_sha^{tree}")" == "$(git rev-parse "$base^{tree}")" ]]
git worktree add --quiet --detach "$out/tagged" "$source_sha"
trap 'git worktree remove --force "$out/tagged" >/dev/null' EXIT
(
 cd "$out/tagged"
 unset GH_TOKEN GITHUB_TOKEN
 "$out/content-tool" --release-gate >&2
 "$out/content-tool" --record-baseline >&2
 [[ -f RELEASED.md && ! -L RELEASED.md ]]
 if grep -Fq "## $version (" RELEASED.md; then exit 1; fi
 awk -v section="$out/section" '/^## / && !inserted {while ((getline line < section)>0) print line; close(section); inserted=1} {print} END {if (!inserted) exit 1}' RELEASED.md > "$out/history"
 cat "$out/history" > RELEASED.md
 "$out/content-tool" >&2
 git add -- RELEASED.md scripts/release-content-baseline.json
 git diff --cached --no-renames --name-only -z > "$out/paths"
 printf '%s\0' RELEASED.md scripts/release-content-baseline.json | cmp - "$out/paths"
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
[[ "$(find_run release.yml push "$tag")" == "$run"$'\t'"$attempt" ]]
candidate --expect "$ci_receipt"
if [[ "$maintenance" == false ]]; then
 [[ "$(deployed_site)" == "$site_run"$'\t'"$site_attempt"$'\t'"$site_art"$'\t'"$deployment" ]]
fi
[[ "$(build_record)" == "$build_id"$'\t'"$build_hash"$'\t'"$build_time" ]]
[[ "$(api "git/ref/tags/$tag" | jq -er .object.sha)" == "$root_oid" ]]
sums=$(jq -er '[.assets[]|select(.name=="SHA256SUMS")]|select(length==1)|.[0].digest|capture("^sha256:(?<sum>[a-f0-9]{64})$").sum' "$out/page.json")
jq -n --arg sums "$sums" --arg deployment "$deployment" --argjson site_run "$site_run" --argjson site_attempt "$site_attempt" --argjson site_art "$site_art" --arg tag "$tag" --arg sha "$source_sha" --argjson run "$run" --argjson attempt "$attempt" --argjson ci "$ci" --argjson ci_attempt "${ci_receipt#*/}" --argjson build "$build_id" --arg build_hash "$build_hash" --argjson artifact "$artifact" --arg digest "$hash" '{checksums_sha256:$sums,deployment_url:(if $deployment=="" then null else $deployment end),site_run_id:$site_run,site_attempt:$site_attempt,site_artifact_id:$site_art,tag:$tag,source_sha:$sha,release_run_id:$run,release_attempt:$attempt,candidate_ci_id:$ci,candidate_attempt:$ci_attempt,build_artifact_id:$build,build_artifact_digest:$build_hash,record_artifact_id:$artifact,record_artifact_digest:$digest}' > "$out/receipt.json"
