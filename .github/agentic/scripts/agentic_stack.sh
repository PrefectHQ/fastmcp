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

DEPLOYMENTS=(cloud-triage-intake cloud-triage-memory-sync cloud-triage-follow-through cloud-triage-health contributor-reassess cloud-pr-review fastmcp-stats)
# Deployments that no longer exist (replaced by code-node plans, or folded into
# intake); deploy removes them. The batch controller and verification deployment
# became the item plan (code-plans/item.json).
RETIRED=(fastmcp-triage-digest/cloud-triage-digest fastmcp-triage-audit/cloud-triage-audit fastmcp-triage-verify/cloud-triage-verify fastmcp-triage-finalize/cloud-triage-finalize contributor-vouch/contributor-vouch fastmcp-stack-batch/cloud-stack-batch fastmcp-verify-contribution/cloud-contribution-verification fastmcp-triage-sweep/cloud-triage-sweep)
# Runs that must finish before a deploy. Memory sync and health check are short and
# always have a scheduled run queued, so they are registered but never waited on.
# Plan files of roles whose flows were deleted. An older commit still has them, so a
# rollback skips them instead of refusing for want of a pinned flow.
# Code-plan flows whose plan was folded into another (the audit into the digest).
RETIRED_FLOWS=(fastmcp-stack-audit)
RETIRED_PLANS=(workflows/fastmcp-stack-assess.plan.json workflows/fastmcp-stack-reproduce.plan.json workflows/fastmcp-triage.plan.json)
DRAIN=(cloud-triage-intake)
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

validate() {
  local scratch role file
  scratch=$(mktemp -d)
  for file in workflows/*.plan.json; do
    role=$(basename "$file" .plan.json)
    fill . "$file" "$UNPINNED" > "$scratch/$role.json"
    api POST /execution-plans/validate --data "@$scratch/$role.json" | jq -e '.valid == true'
  done
  rm -rf "$scratch"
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
  for name in "${DEPLOYMENTS[@]}"; do args+=(--name "$name"); done
  scratch=$(mktemp -d)
  locked prefect-file "$scratch/prefect.json"
  FASTMCP_AGENTIC_REF=$revision uv run --locked prefect --no-prompt deploy \
    --prefect-file "$scratch/prefect.json" "${args[@]}"
  rm -rf "$scratch"
}

# Check every scheduled code-node plan (code-plans/*.json) before anything is
# registered, so a missing or invalid plan stops a deploy before it changes anything.
validate_code_plans() {
  local work file files=(code-plans/*.json)
  [[ -f ${files[0]} ]] || { echo 'No code-node plans in code-plans/' >&2; exit 1; }
  work=$(mktemp -d)
  for file in "${files[@]}"; do
    fill .plan "$file" "$UNPINNED" > "$work/validate.json"
    api POST /execution-plans/validate --data "@$work/validate.json" | jq -e '.valid == true' >/dev/null || {
      echo "$file is not a valid plan" >&2; exit 1;
    }
  done
}

# Publish each scheduled code-node plan with its code nodes loading `revision`,
# activate it, and make its schedules match. Schedules start whichever version is
# active when they fire, so there is nothing to repin.
publish_code_plans() {
  local revision=$1 work file flow version schedule name existing
  validate_code_plans
  work=$(mktemp -d)
  for file in code-plans/*.json; do
    jq '{name: .flow}' "$file" > "$work/flow.json"
    flow=$(api POST /flows/ --data "@$work/flow.json" | jq -er .id)
    fill .plan "$file" "$revision" > "$work/plan.json"
    version=$(api POST "/flows/$flow/execution-plan/versions" --data "@$work/plan.json" | jq -er .id)
    api POST "/flows/$flow/execution-plan/versions/$version/activate" >/dev/null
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
  for name in "${RETIRED[@]}"; do
    if api GET "/deployments/name/$name" > "$work/retired.json" 2>/dev/null; then
      api DELETE "/deployments/$(jq -er .id "$work/retired.json")" >/dev/null
      echo "removed deployment $name"
    fi
  done
  for name in "${RETIRED_FLOWS[@]}"; do
    # An older checkout (a rollback) may still publish this flow's plan.
    if jq -se --arg name "$name" 'any(.[]; .flow == $name)' code-plans/*.json >/dev/null; then
      continue
    fi
    if api GET "/flows/name/$name" > "$work/retired.json" 2>/dev/null; then
      api DELETE "/flows/$(jq -er .id "$work/retired.json")" >/dev/null
      echo "removed flow $name"
    fi
  done
  rm -rf "$work"
}

# The flow each committed agent plan is published to, keyed by plan role: the
# stack roles from the issue automation, the PR reviewer from the triage config.
plan_pins() {
  jq -e --slurpfile config "$2" '
    [.[] | select(.name == "fastmcp-triage-on-github-issue")][0].actions[0].parameters.runtime
    | .plans + {pr_review: $config[0].value.pr_review.plan}
    | with_entries(select(.value.flow_id))' "$1"
}

# The role a committed plan file is published as: a stack role.
plan_role() {
  local role=${1#workflows/}
  role=${role%.plan.json}
  case $role in
    fastmcp-stack-*) echo "${role#fastmcp-stack-}" ;;
    *) echo "No role for $1" >&2; return 1 ;;
  esac
}

# Publish and activate each changed plan on its flow; print the new pins. The
# plans were validated before registration.
publish_plans() {
  local changed=$1 pins=$2 work=$3 file role flow version result='{}'
  while read -r file; do
    role=$(plan_role "$file")
    flow=$(jq -er --arg role "$role" '.[$role].flow_id' "$pins")
    fill . "$file" "$UNPINNED" > "$work/plan.json"
    version=$(api POST "/flows/$flow/execution-plan/versions" --data "@$work/plan.json" | jq -er .id)
    api POST "/flows/$flow/execution-plan/versions/$version/activate" >/dev/null
    result=$(jq -c --arg role "$role" --arg flow "$flow" --arg version "$version" \
      '.[$role] = {flow_id: $flow, version_id: $version}' <<<"$result")
    echo "published $file to $flow as $version" >&2
  done < "$changed"
  echo "$result"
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
  code-plans)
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
    # Compare built plans, not their sources: a change to a runtime-only part of the
    # plan modules (an output validator) leaves every plan the same.
    git diff --relative --name-only --diff-filter=d "$current" "$revision" -- 'workflows/*.plan.json' \
      | { grep -vxF -f <(printf '%s\n' "${RETIRED_PLANS[@]}") || true; } > "$scratch/changed-plans"
    if [[ -s $scratch/changed-plans ]]; then
      api GET /variables/name/fastmcp_triage_config > "$scratch/config.json"
      plan_pins "$scratch/automations.json" "$scratch/config.json" > "$scratch/pins.json"
      # Every changed plan needs a pinned flow before anything is registered.
      while read -r file; do
        role=$(plan_role "$file")
        jq -e --arg role "$role" '.[$role].flow_id' "$scratch/pins.json" >/dev/null || {
          echo "No pinned flow for $file" >&2; exit 1;
        }
        fill . "$file" "$UNPINNED" > "$scratch/plan.json"
        api POST /execution-plans/validate --data "@$scratch/plan.json" | jq -e '.valid == true' >/dev/null || {
          echo "$file is not a valid plan" >&2; exit 1;
        }
      done < "$scratch/changed-plans"
    fi
    validate
    validate_code_plans
    jq -n --argjson names "$(json_list "${DRAIN[@]}")" \
      '{deployments:{name:{any_:$names}},flow_runs:{state:{type:{any_:["SCHEDULED","PENDING","RUNNING","PAUSED","CANCELLING"]}}},limit:10}' \
      > "$scratch/active.json"
    api POST /flow_runs/filter --data "@$scratch/active.json" > "$scratch/runs.json"
    jq -e 'length == 0' "$scratch/runs.json" >/dev/null || {
      echo 'Triage runs are in flight; deploy once they finish:' >&2
      jq -r '.[] | "  \(.name) \(.state_type)"' "$scratch/runs.json" >&2
      exit 1
    }
    register
    publish_code_plans "$revision"
    # A PR review refuses to run an agent plan that isn't its flow's active version,
    # so repin changed plans right after activating them. Intake uses the commit it
    # was deployed from, so an event that arrives before the repin still runs.
    if [[ -s $scratch/changed-plans ]]; then
      publish_plans "$scratch/changed-plans" "$scratch/pins.json" "$scratch" > "$scratch/new-pins.json"
      if jq -e '.pr_review' "$scratch/new-pins.json" >/dev/null; then
        jq --slurpfile pins "$scratch/new-pins.json" \
          '{value: (.value | .pr_review.plan = $pins[0].pr_review)}' "$scratch/config.json" > "$scratch/config-patch.json"
        api PATCH /variables/name/fastmcp_triage_config --data "@$scratch/config-patch.json" >/dev/null
      fi
    else
      echo '{}' > "$scratch/new-pins.json"
    fi
    for name in "${TRIGGERS[@]}"; do
      jq --arg name "$name" --arg sha "$revision" --slurpfile pins "$scratch/new-pins.json" '
        .[] | select(.name == $name)
        | .actions[0].parameters.runtime.source_sha = $sha
        | .actions[0].parameters.runtime |= (del(.triage_verify_id, .triage_finalize_id, .triage_plan, .verification_id) | .plans |= del(.assess, .reproduce))
        | .actions[0].parameters.runtime.plans += ($pins[0] | del(.triage, .pr_review))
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
    controller=${4:?managed controller deployment UUID required}
    deployment=${5:?managed intake deployment UUID required}
    operation=${6:?stable operation id required; reuse after an uncertain response}
    [[ $controller =~ ^[0-9a-f-]{36}$ && $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    [[ $operation =~ ^[a-z0-9-]{1,64}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n --slurpfile config "$config" --slurpfile runtime "$runtime" \
      --arg controller "$controller" --arg operation "$operation" \
      '{name:$operation,idempotency_key:("fastmcp-intake-"+$operation),parameters:{config:$config[0],runtime:$runtime[0],controller_id:$controller}}' > "$scratch/request.json"
    api POST "/deployments/$deployment/create_flow_run" --data "@$scratch/request.json"
    ;;
  run)
    batch=${2:?batch JSON file required}
    runtime=${3:?pinned runtime JSON file required}
    deployment=${4:?managed stack controller deployment UUID required}
    [[ $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -e '.id | test("^[a-z0-9-]{1,40}$")' "$batch" >/dev/null
    jq -n --slurpfile batch "$batch" --slurpfile runtime "$runtime" \
      '{name:("stack-"+$batch[0].id),idempotency_key:("fastmcp-stack-"+$batch[0].id),parameters:{batch:$batch[0],runtime:$runtime[0]}}' \
      > "$scratch/request.json"
    api POST "/deployments/$deployment/create_flow_run" --data "@$scratch/request.json"
    ;;
  results)
    run=${2:?controller run UUID required}
    [[ $run =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    api GET "/flow_runs/$run" > "$scratch/run.json"
    jq '{id,state_type,state_name,parameters:{batch:.parameters.batch}}' "$scratch/run.json"
    key=$(jq -er '.parameters.batch.id + "-review-bins"' "$scratch/run.json")
    jq -n --arg run "$run" --arg key "$key" \
      '{artifacts:{key:{any_:[$key]}},flow_runs:{id:{any_:[$run]}},limit:2}' > "$scratch/filter.json"
    api POST /artifacts/filter --data "@$scratch/filter.json" | jq -e 'if length==1 then .[0].data else error("Final review bins not available; inspect the run and retained stage artifacts") end'
    ;;
  events)
    runtime=${2:?pinned runtime JSON file required}
    controller=${3:?managed controller deployment UUID required}
    deployment=${4:?managed intake deployment UUID required}
    notify=${5:-}
    [[ $controller =~ ^[0-9a-f-]{36}$ && $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    [[ -z $notify || $notify =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n --rawfile template workflows/events/github-webhook-template.json.j2 \
      '{name:"fastmcp-triage-github",description:"PrefectHQ/fastmcp issue and pull request events for agentic triage",enabled:true,template:$template}' > "$scratch/webhook.json"
    webhook=$(upsert webhooks "$scratch/webhook.json")
    echo "webhook $webhook"
    for kind in issue pr; do
      jq -n --slurpfile runtime "$runtime" --arg controller "$controller" --arg deployment "$deployment" --arg kind "$kind" '
        ($kind == "issue") as $issue |
        {name:("fastmcp-triage-on-github-" + $kind),
         description:(if $issue then "Consider changed FastMCP issues for bounded triage" else "Refresh issues referenced by ready FastMCP PRs; this does not review the PR itself" end),
         enabled:true,
         trigger:{type:"event",posture:"Reactive",threshold:1,within:60,
           expect:(if $issue then ["fastmcp.github.issues.opened","fastmcp.github.issues.reopened","fastmcp.github.issues.edited"]
                   else ["fastmcp.github.pull_request.opened","fastmcp.github.pull_request.reopened","fastmcp.github.pull_request.synchronize","fastmcp.github.pull_request.edited","fastmcp.github.pull_request.ready_for_review"] end),
           match:({"github.repository":"PrefectHQ/fastmcp","github.kind":$kind,"github.sender.type":"User"}
             + if $issue then {} else {"github.draft":"false","github.issue-reference":"true","github.relevant-change":"true"} end),
           match_related:{},after:[],for_each:["prefect.resource.id"]},
         actions:[{type:"run-deployment",source:"selected",deployment_id:$deployment,job_variables:null,schedule_after:60,
           parameters:{controller_id:$controller,runtime:$runtime[0],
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
      # The outcome notice replaced this run-start notice.
      jq -n '{limit:200}' > "$scratch/retired.filter"
      api POST /automations/filter --data "@$scratch/retired.filter" \
        | jq -r '.[] | select(.name == "fastmcp-triage-run-started") | .id' \
        | while read -r retired; do
            api DELETE "/automations/$retired" >/dev/null
            echo "removed fastmcp-triage-run-started $retired"
          done
    fi
    ;;
  pr-review-events)
    # Starts cloud-pr-review on each new head of a ready PR opened by a person.
    # The flow itself skips contributor PRs, which the issue lane reviews.
    deployment=${2:?managed cloud-pr-review deployment UUID required}
    [[ $deployment =~ ^[0-9a-f-]{36}$ ]] || exit 2
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    jq -n --arg deployment "$deployment" '
      {name:"fastmcp-pr-review-on-github-pr",
       description:"Adversarially review each new head of a ready maintainer PR",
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
    runtime=${2:?pinned runtime JSON file required}
    notify=${3:?notification block document UUID required}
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
       description:"Notify once per failed intake run; degraded runs (an issue triage gave up on) reach Slack through the weekday health check instead",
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
    echo 'Usage: agentic_stack.sh validate | register | code-plans | deploy | intake CONFIG RUNTIME CONTROLLER DEPLOYMENT OPERATION | run BATCH RUNTIME DEPLOYMENT | results RUN | events RUNTIME CONTROLLER DEPLOYMENT [NOTIFY_BLOCK] | alerts RUNTIME NOTIFY_BLOCK' >&2
    exit 2
    ;;
esac
