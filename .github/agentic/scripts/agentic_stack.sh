#!/usr/bin/env bash
set -euo pipefail
SCRIPTS=$(cd "$(dirname "$0")" && pwd)
# FASTMCP_AGENTIC_DIR lets a newer driver operate on an older checkout (rollback).
cd "${FASTMCP_AGENTIC_DIR:-$(dirname "$0")/..}"
: "${PREFECT_API_URL:?Set the Prefect Cloud workspace API URL}"
[[ $PREFECT_API_URL == https://api.prefect.cloud/api/accounts/*/workspaces/* ]] || {
  echo "Expected a Prefect Cloud workspace API URL" >&2; exit 2;
}
unset PREFECT_API_AUTH_STRING
api() { uv run --locked prefect --no-prompt api "$@" </dev/null; }
upsert() {
  local kind=$1 body=$2 name id
  name=$(jq -r .name "$body")
  jq -n '{limit:200}' > "$body.filter"
  id=$(api POST "/$kind/filter" --data "@$body.filter" | jq -r --arg name "$name" 'map(select(.name==$name)) | if length>1 then error("duplicate \($name)") else (.[0].id // "") end')
  if [[ -n $id ]]; then api PUT "/$kind/$id" --data "@$body" >/dev/null; echo "$id"
  else api POST "/$kind/" --data "@$body" | jq -er .id; fi
}

# The one agent plan published by itself. The others are nodes of code-plans/.
REVIEW_PLAN=workflows/fastmcp-stack-pr_review.plan.json
# Runs that must finish before a deploy. Scheduled jobs always have a run queued, so
# they are registered but never waited on.
DRAIN=(cloud-triage-intake)
DRAIN_WAIT=${DRAIN_WAIT:-2700} DRAIN_POLL=${DRAIN_POLL:-15}
TRIGGERS=(fastmcp-triage-on-github-issue fastmcp-triage-on-github-pr)
json_list() { printf '%s\n' "$@" | jq -R . | jq -sc .; }

# Committed plans hold placeholders for the commit, this workspace's API URL and
# the memory server URL (fastmcp_triage_config.memory_server.url), so no workspace
# detail is committed, and for the packages each code node installs, which come from
# uv.lock. `fill FILTER FILE SHA` prints {plan} with them filled in.
MEMORY_SERVER_URL=${MEMORY_SERVER_URL:-}
LOCKED='{}'
locked() { uv run --locked python "$SCRIPTS/locked.py" "$@"; }
load_locked() {
  local flows memory
  # A plan from before the placeholders existed (a rollback) names its own packages.
  [[ $LOCKED == '{}' ]] && grep -q __LOCKED_REQUIREMENTS "$1" || return 0
  flows=$(locked requirements)
  memory=$(locked requirements memory-server)
  LOCKED=$(jq -nc --argjson flows "$flows" --argjson memory "$memory" \
    '{"__LOCKED_REQUIREMENTS__": $flows, "__LOCKED_REQUIREMENTS_memory-server__": $memory}')
}
load_memory_url() {
  [[ -n $MEMORY_SERVER_URL ]] || MEMORY_SERVER_URL=$(
    api GET /variables/name/fastmcp_triage_config | jq -er '.value.memory_server.url'
  )
}
fill() {
  load_memory_url
  load_locked "$2"
  jq --argjson locked "$LOCKED" --arg sha "$3" --arg api "$PREFECT_API_URL" --arg memory "$MEMORY_SERVER_URL" \
    "def packages: reduce (\$locked | to_entries[]) as \$pin (.; gsub(\$pin.key; \$pin.value | tojson));
     {plan: ($1 | walk(if type == \"string\" then packages else . end) | tojson | gsub(\"__FASTMCP_SOURCE_SHA__\"; \$sha) | gsub(\"__PREFECT_API_URL__\"; \$api) | gsub(\"__MEMORY_SERVER_URL__\"; \$memory) | fromjson)}" \
    "$2"
}
UNPINNED=__FASTMCP_SOURCE_SHA__

# Check that Cloud would accept a committed plan. FILTER picks the plan in FILE.
validate_plan() {
  local filter=$1 file=$2 body
  body=$(mktemp)
  fill "$filter" "$file" "$UNPINNED" > "$body"
  api POST /execution-plans/validate --data "@$body" | jq -e '.valid == true' >/dev/null || {
    echo "$file is not a valid plan" >&2; exit 1;
  }
  rm -f "$body"
}

# Check every plan before anything is registered, so a missing or invalid one stops a
# deploy before it changes anything.
validate() {
  local file code_plans=(code-plans/*.json)
  [[ -f ${code_plans[0]} ]] || { echo 'No code-node plans in code-plans/' >&2; exit 1; }
  for file in workflows/*.plan.json; do validate_plan . "$file"; done
  for file in "${code_plans[@]}"; do validate_plan .plan "$file"; done
}

register() {
  local revision published name scratch args=()
  [[ -z $(git status --porcelain) ]] || {
    echo 'Commit local changes before registration' >&2; exit 1;
  }
  revision=$(git rev-parse HEAD)
  published=$(gh api "repos/PrefectHQ/fastmcp/commits/$revision" --jq .sha)
  [[ $published == "$revision" ]] || {
    echo 'Source commit must be available in PrefectHQ/fastmcp' >&2; exit 1;
  }
  scratch=$(mktemp -d)
  locked prefect-file "$scratch/prefect.json"
  while read -r name; do args+=(--name "$name"); done < <(jq -r '.deployments[].name' "$scratch/prefect.json")
  FASTMCP_AGENTIC_REF=$revision uv run --locked prefect --no-prompt deploy \
    --prefect-file "$scratch/prefect.json" "${args[@]}"
  rm -rf "$scratch"
}

# Publish the plan in FILE to the flow NAME, its code nodes loading `revision`, and
# activate it. Sets `flow` and `version`.
publish_plan() {
  local file=$1 name=$2 revision=$3 work=$4
  jq -n --arg name "$name" '{name: $name}' > "$work/flow.json"
  flow=$(api POST /flows/ --data "@$work/flow.json" | jq -er .id)
  fill .plan "$file" "$revision" > "$work/plan.json"
  version=$(api POST "/flows/$flow/execution-plan/versions" --data "@$work/plan.json" | jq -er .id)
  api POST "/flows/$flow/execution-plan/versions/$version/activate" >/dev/null
}

# Publish each plan in code-plans/, and make its schedules match (the item plan has none: intake starts it). A run
# uses whichever version is active when it starts, so there is nothing to repin.
publish_code_plans() {
  local revision=$1 work file flow version schedule name existing
  work=$(mktemp -d)
  for file in code-plans/*.json; do
    publish_plan "$file" "$(jq -r .flow "$file")" "$revision" "$work"
    api GET "/flows/$flow/execution-plan/schedules" > "$work/existing.json"
    while read -r schedule; do
      name=$(jq -r .name <<<"$schedule")
      jq '. + {active: true}' <<<"$schedule" > "$work/schedule.json"
      existing=$(jq -r --arg name "$name" '.schedules[] | select(.name == $name) | .id' "$work/existing.json")
      if [[ -n $existing ]]; then
        api PATCH "/flows/$flow/execution-plan/schedules/$existing" --data "@$work/schedule.json" >/dev/null
      else
        api POST "/flows/$flow/execution-plan/schedules" --data "@$work/schedule.json" >/dev/null
      fi
    done < <(jq -c '.schedules[]' "$file")
    # A schedule no longer in the file would keep starting runs.
    jq -r --slurpfile file "$file" '.schedules[] | select(.name | IN($file[0].schedules[].name) | not) | .id' "$work/existing.json" \
      | while read -r stale; do api DELETE "/flows/$flow/execution-plan/schedules/$stale" >/dev/null; done
    echo "published $file to $(jq -r .flow "$file") as $version"
  done
  rm -rf "$work"
}

# Publish and activate the PR reviewer's plan, and pin the new version in the triage
# config: a review refuses to run any version but the active one.
publish_review_plan() {
  local work=$1 config=$1/config.json flow version
  flow=$(jq -er '.value.pr_review.plan.flow_id' "$config")
  fill . "$REVIEW_PLAN" "$UNPINNED" > "$work/plan.json"
  version=$(api POST "/flows/$flow/execution-plan/versions" --data "@$work/plan.json" | jq -er .id)
  api POST "/flows/$flow/execution-plan/versions/$version/activate" >/dev/null
  # The variable is written whole, so read it again: someone may have changed another
  # setting while the deploy waited.
  api GET /variables/name/fastmcp_triage_config > "$config"
  jq --arg version "$version" '{value: (.value | .pr_review.plan.version_id = $version)}' \
    "$config" > "$work/config-patch.json"
  api PATCH /variables/name/fastmcp_triage_config --data "@$work/config-patch.json" >/dev/null
  echo "published $REVIEW_PLAN to $flow as $version"
}

# The name and code of each deployment in the prefect.yaml on stdin.
declared() {
  uv run --locked python -c 'import json, sys, yaml
print(json.dumps([{k: d[k] for k in ("name", "entrypoint")} for d in yaml.safe_load(sys.stdin)["deployments"]]))'
}

# Pause the jobs the live commit declares and this checkout doesn't, so deleting a job's
# file is all it takes to stop it. Both sides come from the repo, so nothing a deploy
# didn't set up is ever touched. Pausing keeps the run history, and a deploy of a
# checkout that declares the job again starts it again.
pause_cut_jobs() {
  local work=$1 current=$2 file flow id name schedule
  git ls-tree --name-only "$current" code-plans/ > "$work/live-plans.txt"
  while read -r file; do
    git show "$current:./$file" > "$work/live-plan.json"
    flow=$(jq -er .flow "$work/live-plan.json")
    if jq -se --arg flow "$flow" 'any(.[]; .flow == $flow)' code-plans/*.json >/dev/null; then
      continue
    fi
    jq -n --arg flow "$flow" '{flows: {name: {any_: [$flow]}}}' > "$work/filter-cut.json"
    api POST /flows/filter --data "@$work/filter-cut.json" > "$work/cut.json"
    id=$(jq -r '.[0].id // ""' "$work/cut.json")
    [[ -n $id ]] || continue
    api GET "/flows/$id/execution-plan/schedules" > "$work/existing.json"
    # As the live commit's file wrote each schedule, only inactive.
    jq -c --slurpfile live "$work/existing.json" '.schedules[] | . as $schedule
      | $live[0].schedules[] | select(.name == $schedule.name)
      | {id, body: ($schedule + {active: false})}' "$work/live-plan.json" > "$work/pause.jsonl"
    while read -r schedule; do
      jq .body <<<"$schedule" > "$work/schedule.json"
      api PATCH "/flows/$id/execution-plan/schedules/$(jq -r .id <<<"$schedule")" --data "@$work/schedule.json" >/dev/null
    done < "$work/pause.jsonl"
    echo "paused $flow: this commit has no plan for it"
  done < "$work/live-plans.txt"

  git show "$current:./prefect.yaml" | declared > "$work/live-deployments.json"
  declared < prefect.yaml > "$work/kept-deployments.json"
  jq --slurpfile kept "$work/kept-deployments.json" 'map(select(.name | IN($kept[0][].name) | not))' \
    "$work/live-deployments.json" > "$work/cut-deployments.json"
  jq -e 'length > 0' "$work/cut-deployments.json" >/dev/null || return 0
  jq '{deployments: {name: {any_: map(.name)}}}' "$work/cut-deployments.json" > "$work/filter-cut.json"
  api POST /deployments/filter --data "@$work/filter-cut.json" > "$work/cut.json"
  # Another project may use the same name; the code it runs has to match too.
  jq -r --slurpfile cut "$work/cut-deployments.json" '.[]
    | select([.name, .entrypoint] | IN($cut[0][] | [.name, .entrypoint])) | [.id, .name] | @tsv' \
    "$work/cut.json" > "$work/pause.tsv"
  echo '{"paused": true}' > "$work/paused.json"
  while IFS=$'\t' read -r id name; do
    api PATCH "/deployments/$id" --data "@$work/paused.json" >/dev/null
    echo "paused deployment $name: this commit doesn't declare it"
    # Pausing stops its schedules. An automation can still start it, and a deploy
    # doesn't own those.
    jq -r --arg id "$id" --arg name "$name" '.[] | select(.enabled and any(.actions[]; .deployment_id? == $id))
      | "::warning::the automation \(.name) still starts \($name); disable it"' "$work/automations.json"
  done < "$work/pause.tsv"
}

# Take the settings this checkout no longer reads out of the live config, so removing a
# setting's last reader is all it takes to retire it. A rollback keeps them: the commits
# after it still read them.
drop_unused_settings() {
  local work=$1 config=$1/settings.json current=$2 revision=$3
  git merge-base --is-ancestor "$current" "$revision" || return 0
  grep -qs '^def used' flows/settings.py || return 0
  api GET /variables/name/fastmcp_triage_config > "$config"
  jq .value "$config" | uv run --locked python -m flows.settings used > "$work/used.json"
  jq -e --slurpfile used "$work/used.json" '.value != $used[0]' "$config" >/dev/null || return 0
  jq '{value: .}' "$work/used.json" > "$work/settings-patch.json"
  api PATCH /variables/name/fastmcp_triage_config --data "@$work/settings-patch.json" >/dev/null
  jq -r --slurpfile used "$work/used.json" '.value | paths | select(. as $path
    | ($used[0] | getpath($path[:-1]) | has($path[-1]) | not)?) | "removed unused setting \(join("."))"' "$config"
}

# Distinct source_sha values pinned by the two triage automations, as a JSON list.
live_sources() {
  jq -ec --argjson names "$(json_list "${TRIGGERS[@]}")" '
    [.[] | select(.name | IN($names[]))] as $found
    | if ([$found[].name] | sort) != ($names | sort)
      then error("Expected exactly one of each triage automation") else . end
    | [$found[].actions[0].parameters.runtime.source_sha] | unique
    | if all(test("^[a-f0-9]{40}$")) then . else error("Invalid source_sha") end' "$1"
}

case "${1:-}" in
  validate)
    validate
    ;;
  register)
    register
    ;;
  # What this checkout's backlog pass would decide about the items in NUMBERS (a JSON
  # list), written to OUT. It runs on a flow of its own that nothing schedules, and a
  # preview run records and posts nothing.
  preview)
    numbers=${2:?JSON list of item numbers required} out=${3:?output file required}
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    publish_plan code-plans/backlog.json fastmcp-stack-backlog-preview "$(git rev-parse HEAD)" "$scratch"
    jq -n --argjson numbers "$numbers" \
      '{name: "preview", parameters: {numbers: $numbers, preview: true}}' > "$scratch/run.json"
    run=$(api POST "/flows/$flow/execution-plan/runs" --data "@$scratch/run.json" | jq -er .id)
    echo "preview run $run"
    # A finished run can still be writing its output.
    until api GET "/flow_runs/$run/execution-plan" > "$scratch/seen.json" &&
      jq -e '(.status | IN("failed", "cancelled", "blocked")) or
        (.status == "completed" and all(.outputs[]?; .status == "available"))' "$scratch/seen.json" >/dev/null; do
      sleep "$DRAIN_POLL"
    done
    [[ $(jq -r .status "$scratch/seen.json") == completed ]] || {
      echo "The preview run ended $(jq -r .status "$scratch/seen.json")" >&2; exit 1;
    }
    api GET "/flow_runs/$run/execution-plan/outputs/result" > "$scratch/result.json"
    jq -e --arg run "$run" '.delivery | select(.mode == "preview") | {run: $run, items}' \
      "$scratch/result.json" > "$out"
    ;;
  code-plans)
    validate
    publish_code_plans "$(git rev-parse HEAD)"
    ;;
  deploy)
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    revision=$(git rev-parse HEAD)
    jq -n '{limit:200}' > "$scratch/filter.json"
    api POST /automations/filter --data "@$scratch/filter.json" > "$scratch/automations.json"
    # An interrupted deploy can leave one automation on the target already; treat
    # the other commit as live so a retry finishes the repin.
    current=$(live_sources "$scratch/automations.json" | jq -er --arg revision "$revision" '
      map(select(. != $revision))
      | if length == 0 then $revision elif length == 1 then .[0]
        else error("Triage automations are pinned to several commits; repin them by hand") end')
    if [[ $current == "$revision" ]]; then
      echo "Already deployed $revision"; exit 0
    fi
    git cat-file -e "$current^{commit}" 2>/dev/null || {
      echo "Live source $current is not in this checkout; fetch full history" >&2; exit 1;
    }
    # Compare the built plan, not its source, so a change that leaves the plan the same
    # publishes nothing.
    review_changed=
    if ! git diff --relative --quiet "$current" "$revision" -- "$REVIEW_PLAN"; then
      review_changed=yes
      api GET /variables/name/fastmcp_triage_config > "$scratch/config.json"
      jq -e '.value.pr_review.plan.flow_id' "$scratch/config.json" >/dev/null || {
        echo 'fastmcp_triage_config names no flow for the PR reviewer (pr_review.plan)' >&2; exit 1;
      }
    fi
    validate
    jq -n --argjson names "$(json_list "${DRAIN[@]}")" \
      '{deployments:{name:{any_:$names}},flow_runs:{state:{type:{any_:["SCHEDULED","PENDING","RUNNING","PAUSED","CANCELLING"]}}},limit:10}' \
      > "$scratch/active.json"
    # New runs keep starting, so take the first moment none is in flight.
    SECONDS=0
    until api POST /flow_runs/filter --data "@$scratch/active.json" > "$scratch/runs.json" &&
      jq -e 'length == 0' "$scratch/runs.json" >/dev/null; do
      jq -r '.[] | "Waiting for \(.name) \(.state_type)"' "$scratch/runs.json" >&2
      if ((SECONDS >= DRAIN_WAIT)); then
        echo "Triage runs were still in flight after ${DRAIN_WAIT}s; nothing was deployed" >&2
        exit 1
      fi
      sleep "$DRAIN_POLL"
    done
    # An automation may have been edited during the wait.
    api POST /automations/filter --data "@$scratch/filter.json" > "$scratch/automations.json"
    register
    publish_code_plans "$revision"
    if [[ -n $review_changed ]]; then
      publish_review_plan "$scratch"
    fi
    # Before the repin, so a deploy that stops here is retried whole.
    pause_cut_jobs "$scratch" "$current"
    drop_unused_settings "$scratch" "$current" "$revision"
    # Intake used to take a controller id and pinned agent plans. A rollback to a commit
    # that still does needs both again; it checks that they are there and reads neither.
    needs_pins=$(grep -q controller_id flows/triage.py 2>/dev/null && echo true || echo false)
    for name in "${TRIGGERS[@]}"; do
      jq --arg name "$name" --arg sha "$revision" --argjson needs_pins "$needs_pins" '
        .[] | select(.name == $name)
        | .actions[0] |= (
            .deployment_id as $id
            | .parameters.runtime.source_sha = $sha
            | if $needs_pins
              then .parameters.controller_id = $id
                | .parameters.runtime.plans = {triage_review: {flow_id: $id, version_id: $id}}
              else del(.parameters.controller_id, .parameters.runtime.plans, .parameters.runtime.publish_reviews) end)
        | with_entries(select(.key | IN("name","description","enabled","tags","trigger","actions","actions_on_trigger","actions_on_resolve")))' \
        "$scratch/automations.json" > "$scratch/$name.json"
      id=$(jq -er --arg name "$name" '.[] | select(.name == $name) | .id' "$scratch/automations.json")
      api PUT "/automations/$id" --data "@$scratch/$name.json" >/dev/null
    done
    api POST /automations/filter --data "@$scratch/filter.json" > "$scratch/automations.json"
    [[ $(live_sources "$scratch/automations.json") == "[\"$revision\"]" ]] || {
      echo 'Automations did not take the new source_sha; roll back by deploying the previous commit' >&2; exit 1;
    }
    echo "Deployed $revision (was $current)"
    ;;
  intake)
    config=${2:?intake configuration JSON file required}
    runtime=${3:?pinned runtime JSON file required}
    deployment=${4:?managed intake deployment UUID required}
    operation=${5:?stable operation id required; reuse after an uncertain response}
    [[ $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    [[ $operation =~ ^[a-z0-9-]{1,64}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n --slurpfile config "$config" --slurpfile runtime "$runtime" --arg operation "$operation" \
      '{name:$operation,idempotency_key:("fastmcp-intake-"+$operation),parameters:{config:$config[0],runtime:$runtime[0]}}' > "$scratch/request.json"
    api POST "/deployments/$deployment/create_flow_run" --data "@$scratch/request.json"
    ;;
  events)
    runtime=${2:?pinned runtime JSON file required}
    deployment=${3:?managed intake deployment UUID required}
    notify=${4:-}
    [[ $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    [[ -z $notify || $notify =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n --rawfile template workflows/events/github-webhook-template.json.j2 \
      '{name:"fastmcp-triage-github",description:"PrefectHQ/fastmcp issue and pull request events for agentic triage",enabled:true,template:$template}' > "$scratch/webhook.json"
    webhook=$(upsert webhooks "$scratch/webhook.json")
    echo "webhook $webhook"
    for kind in issue pr; do
      jq -n --slurpfile runtime "$runtime" --arg deployment "$deployment" --arg kind "$kind" '
        ($kind == "issue") as $issue |
        {name:("fastmcp-triage-on-github-" + $kind),
         description:(if $issue then "Triage a new or changed issue" else "Triage the issue behind a new or changed contributor PR" end),
         enabled:true,
         trigger:{type:"event",posture:"Reactive",threshold:1,within:60,
           expect:(if $issue then ["fastmcp.github.issues.opened","fastmcp.github.issues.reopened","fastmcp.github.issues.edited"]
                   else ["fastmcp.github.pull_request.opened","fastmcp.github.pull_request.reopened","fastmcp.github.pull_request.synchronize","fastmcp.github.pull_request.edited","fastmcp.github.pull_request.ready_for_review"] end),
           match:({"github.repository":"PrefectHQ/fastmcp","github.kind":$kind,"github.sender.type":"User"}
             + if $issue then {} else {"github.draft":"false","github.issue-reference":"true","github.relevant-change":"true"} end),
           match_related:{},after:[],for_each:["prefect.resource.id"]},
         actions:[{type:"run-deployment",source:"selected",deployment_id:$deployment,job_variables:null,schedule_after:60,
           parameters:{runtime:$runtime[0],
             config:({queue:"events",max_items:3,
               sender:{"__prefect_kind":"jinja",template:"{{ event.resource[\"github.sender.login\"] }}"}}
               + {(if $issue then "issues" else "pull_requests" end):
               {"__prefect_kind":"json",value:{"__prefect_kind":"jinja",template:"[{{ event.resource[\"github.number\"]|int }}]"}}})}}],
         actions_on_trigger:[],actions_on_resolve:[]}' > "$scratch/automation-$kind.json"
      echo "automation $kind $(upsert automations "$scratch/automation-$kind.json")"
    done
    if [[ -n $notify ]]; then
      jq -n --arg notify "$notify" '
        {name:"fastmcp-triage-outcome",description:"Post issues a finished intake left for a maintainer; intakes with nothing to decide stay quiet",enabled:true,
         trigger:{type:"event",posture:"Reactive",threshold:1,within:0,expect:["fastmcp.triage.outcome"],
           match:{"prefect.resource.id":"fastmcp.triage.intake.*"},match_related:{},
           after:[],for_each:["prefect.resource.id"]},
         actions:[{type:"send-notification",block_document_id:$notify,
           subject:"",body:"{{ event.payload.text }}"}],
         actions_on_trigger:[],actions_on_resolve:[]}' > "$scratch/automation-notify.json"
      echo "automation notify $(upsert automations "$scratch/automation-notify.json")"
    fi
    ;;
  pr-review-events)
    # Starts cloud-pr-review on each new commit of a ready PR.
    deployment=${2:?managed cloud-pr-review deployment UUID required}
    [[ $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n --arg deployment "$deployment" '
      {name:"fastmcp-pr-review-on-github-pr",
       description:"Review each new commit of a ready PR into main",
       enabled:true,
       trigger:{type:"event",posture:"Reactive",threshold:1,within:60,
         expect:["fastmcp.github.pull_request.opened","fastmcp.github.pull_request.reopened","fastmcp.github.pull_request.synchronize","fastmcp.github.pull_request.ready_for_review"],
         match:{"github.repository":"PrefectHQ/fastmcp","github.kind":"pr","github.sender.type":"User","github.draft":"false"},
         match_related:{},after:[],for_each:["prefect.resource.id"]},
       actions:[{type:"run-deployment",source:"selected",deployment_id:$deployment,job_variables:null,schedule_after:60,
         parameters:{number:{"__prefect_kind":"json",value:{"__prefect_kind":"jinja",template:"{{ event.resource[\"github.number\"]|int }}"}}}}],
       actions_on_trigger:[],actions_on_resolve:[]}' > "$scratch/automation-pr-review.json"
    echo "automation pr-review $(upsert automations "$scratch/automation-pr-review.json")"
    ;;
  alerts)
    notify=${2:?notification block document UUID required}
    [[ $notify =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n '{deployments:{name:{any_:["cloud-triage-intake"]}},limit:2}' > "$scratch/filter.json"
    api POST /deployments/filter --data "@$scratch/filter.json" > "$scratch/deployments.json"
    jq -e 'length == 1' "$scratch/deployments.json" >/dev/null || {
      echo 'Expected exactly one intake deployment' >&2; exit 1;
    }
    jq -n --slurpfile deployments "$scratch/deployments.json" --rawfile body workflows/events/failure-notification.txt.j2 --arg notify "$notify" '
      ([$deployments[0][].id | "prefect.deployment." + .]) as $scope |
      {name:"fastmcp-triage-failure-alert",
       description:"Notify once per failed intake run; degraded runs (an issue triage gave up on) reach Slack through the hourly health check instead",
       enabled:true,
       trigger:{type:"event",posture:"Reactive",threshold:1,within:0,
         expect:["prefect.flow-run.Failed","prefect.flow-run.Crashed","prefect.flow-run.TimedOut"],
         match:{"prefect.resource.id":"prefect.flow-run.*"},
         match_related:{"prefect.resource.role":"deployment","prefect.resource.id":$scope},
         after:[],for_each:["prefect.resource.id"]},
       actions:[{type:"send-notification",block_document_id:$notify,
         subject:"",body:$body}],
       actions_on_trigger:[],actions_on_resolve:[]}' > "$scratch/automation-alert.json"
    echo "automation alert $(upsert automations "$scratch/automation-alert.json")"
    ;;
  *)
    cat >&2 <<'USAGE'
Usage: agentic_stack.sh COMMAND

  deploy              publish this checkout: deployments, plans, automations
  register            only register the deployments in prefect.yaml
  code-plans          only publish code-plans/
  validate            check every plan without publishing
  intake CONFIG RUNTIME DEPLOYMENT OPERATION          start one intake run
  events RUNTIME DEPLOYMENT [NOTIFY_BLOCK]            GitHub event automations
  pr-review-events DEPLOYMENT                         PR reviewer automation
  alerts NOTIFY_BLOCK                                 failed-intake alert
USAGE
    exit 2
    ;;
esac
