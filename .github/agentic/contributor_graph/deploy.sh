#!/usr/bin/env bash
# Deploy the contributor graph page to App Engine in the sandbox.
#
# The first run also makes what the page needs, and later runs leave it be:
# a service account that reads only its own secrets, a gate token and a setup
# token, and an empty secret that /setup fills with the sign-in app.
# After the first deploy, open
#   $BASE_URL/setup?key=<contributor-graph-setup-token>
# and tap "Create it on GitHub". Then give the gate its token:
#   gh variable set CONTRIBUTOR_GRAPH_URL -R PrefectHQ/fastmcp -b "$BASE_URL"
#   gcloud secrets versions access latest --secret contributor-graph-gate-token |
#     gh secret set CONTRIBUTOR_GRAPH_TOKEN -R PrefectHQ/fastmcp
set -euo pipefail
project=prefect-sbx-natenowack
account=contributor-graph@$project.iam.gserviceaccount.com
here=$(cd "$(dirname "$0")" && pwd)

if ! gcloud iam service-accounts describe "$account" --project "$project" >/dev/null 2>&1; then
  gcloud iam service-accounts create contributor-graph --project "$project" \
    --display-name "contributor graph page"
fi
for name in contributor-graph-gate-token contributor-graph-setup-token; do
  if ! gcloud secrets describe "$name" --project "$project" >/dev/null 2>&1; then
    python3 -c 'import secrets; print(secrets.token_urlsafe(32), end="")' |
      gcloud secrets create "$name" --project "$project" --data-file=-
  fi
done
if ! gcloud secrets describe contributor-graph-github-app --project "$project" >/dev/null 2>&1; then
  gcloud secrets create contributor-graph-github-app --project "$project"
fi
for name in zds-sec-authority-app-password contributor-graph-gate-token \
  contributor-graph-setup-token contributor-graph-github-app; do
  gcloud secrets add-iam-policy-binding "$name" --project "$project" --quiet \
    --member "serviceAccount:$account" --role roles/secretmanager.secretAccessor >/dev/null
done
gcloud secrets add-iam-policy-binding contributor-graph-github-app --project "$project" \
  --quiet --member "serviceAccount:$account" \
  --role roles/secretmanager.secretVersionAdder >/dev/null

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir "$stage/flows"
cp "$here/app.yaml" "$here/main.py" "$here/page.html" "$stage/"
cp "$here/../flows/agentic_vouch.py" "$here/../flows/agentic_work.py" "$stage/flows/"
printf 'httpx>=0.28,<0.29\npydantic>=2,<3\n' > "$stage/requirements.txt"
gcloud app deploy "$stage/app.yaml" --project "$project" --quiet
