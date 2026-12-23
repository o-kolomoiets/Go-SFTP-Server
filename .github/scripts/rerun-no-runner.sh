#!/usr/bin/env bash
# Runs jobs again that ended because GitHub had no runner for them
# (no-runner.yml). GitHub cancels a job that waited some 15 minutes: "not
# acquired by Runner of type hosted". The macOS jobs meet that for hours on
# a busy day, and ci-ok is red although nothing failed.
#
# It looks at the newest run
# - of ci.yml for the head of main and of every open pull request: a run of
#   an older commit would cancel the newer one, whose concurrency group it
#   shares;
# - of gui-macos.yml and of release.yml, whose guard refuses a tag that is
#   no longer the newest;
# and re-runs its failed jobs when at least one got no runner and no other
# failed: a job that really failed needs a person, who then re-runs or
# pushes. A run that was cancelled, by a person or by a newer push, has the
# conclusion "cancelled", not "failure", and is left alone.
#
# Usage: .github/scripts/rerun-no-runner.sh ATTEMPTS: a run that has had so
# many attempts is left alone too. Needs gh with GH_TOKEN (actions: write,
# contents: read, pull-requests: read), and GITHUB_REPOSITORY as GitHub
# Actions sets it.
set -euo pipefail

attempts=$1
api=repos/$GITHUB_REPOSITORY
status=0

# head_of prints the commit that a ref is on: heads/main, pull/N/head.
head_of() {
  gh api "$api/git/ref/$1" --jq .object.sha
}

# again looks at the newest run of a workflow, or at the newest one for the
# commit that the ref is on.
again() {
  local workflow=$1 ref=${2:-} sha='' query='per_page=1' run id conclusion attempt jobs
  if [[ -n $ref ]]; then
    sha=$(head_of "$ref")
    query="head_sha=$sha&per_page=1"
  fi
  run=$(gh api "$api/actions/workflows/$workflow/runs?$query" \
    --jq '.workflow_runs[] | "\(.id) \(.conclusion) \(.run_attempt)"')
  read -r id conclusion attempt <<<"$run"
  # The conclusion is null while the run goes on.
  if [[ $conclusion != failure ]]; then
    return
  fi

  # A pull request names its jobs itself: without other characters no name
  # can put a workflow command ("::error::", "##[error]") into the log.
  jobs=$(gh api --paginate "$api/actions/runs/$id/jobs?filter=latest&per_page=100" --jq '.jobs[]
    | select(.name != "ci-ok" and .conclusion != "success" and .conclusion != "skipped")
    | (if .conclusion == "cancelled" and (.runner_id // 0) == 0 then "no runner" else "failed" end)
      + ": " + (.name | gsub("[^A-Za-z0-9 ().,_-]"; "?"))')
  if [[ $jobs != *"no runner: "* ]]; then
    return
  fi
  echo "$workflow, ${ref:-newest run}: run $id, attempt $attempt"
  echo "  ${jobs//$'\n'/$'\n  '}"
  if grep -q '^failed: ' <<<"$jobs"; then
    echo "  left alone: not every job lacked a runner"
  elif ((attempt >= attempts)); then
    echo "  left alone after $attempt attempts"
  elif [[ -n $ref && $(head_of "$ref") != "$sha" ]]; then
    echo "  left alone: $ref is on a newer commit now"
  elif gh api --silent --method POST "$api/actions/runs/$id/rerun-failed-jobs"; then
    echo "  runs again"
  else
    status=1
  fi
}

pulls=$(gh api "$api/pulls?state=open&per_page=100" --jq '.[].number')
again ci.yml heads/main
for number in $pulls; do
  again ci.yml "pull/$number/head"
done
again gui-macos.yml
again release.yml
exit "$status"
