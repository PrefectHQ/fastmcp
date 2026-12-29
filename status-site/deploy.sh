#!/usr/bin/env bash
# Build the public site and deploy it to wisp as prefect.io/fastmcp:
#   /        status-site/, the status page
#   /floor/  triage-floor/site/
#   /rules/  status-site/rules/
#
# wisp serves every file with max-age=600, so each module, script and stylesheet
# URL gets ?v=<short sha>: a phone can't mix old and new files. The floor's page
# carries the sha, so anyone can tell which version is live.
#
# Needs a clean tree (the stamp must name the code that ships) and
# WISPCTL_APP_PASSWORD in the environment. DRY_RUN=1 builds the stamped copy,
# prints where it is and deploys nothing.
set -euo pipefail
cd "$(dirname "$0")/.."
[ -n "${DRY_RUN:-}" ] || : "${WISPCTL_APP_PASSWORD:?set WISPCTL_APP_PASSWORD}"
[ -n "${DRY_RUN:-}" ] || [ -z "$(git status --porcelain -- status-site triage-floor/site)" ] || { echo "the site has uncommitted changes" >&2; exit 1; }
sha=$(git rev-parse --short HEAD)
out=$(mktemp -d)
[ -n "${DRY_RUN:-}" ] || trap 'rm -rf "$out"' EXIT
cp status-site/*.html status-site/*.css status-site/*.js "$out/"
cp -R status-site/rules "$out/rules"
cp -R triage-floor/site "$out/floor"
# two older floor pages that people may still have links to
for page in map history; do mkdir "$out/floor/$page"; cp status-site/moved/index.html "$out/floor/$page/"; done
find "$out" -name '*.js' -not -path '*/vendor/*' \
  -exec sed -i.bak -E "s#from \"(\.\.?)/([a-z-]+)\.js\"#from \"\1/\2.js?v=$sha\"#g" {} +
find "$out" -name '*.html' -exec sed -i.bak -E \
  -e "s#(href|src)=\"([a-z./-]+\.(css|js))\"#\1=\"\2?v=$sha\"#g" \
  -e "s#<span id=\"build\" class=\"build\">dev</span>#<span id=\"build\" class=\"build\">$sha</span>#" {} +
find "$out" -name '*.bak' -delete
grep -q "class=\"build\">$sha<" "$out/floor/index.html" || { echo "build stamp not written" >&2; exit 1; }
if [ -n "${DRY_RUN:-}" ]; then echo "$out"; exit 0; fi
WISPCTL_NO_KEYCHAIN=1 WISPCTL_NO_PROGRESS=1 WISPCTL_NO_BROWSER=1 wispctl deploy prefect.io -p "$out" -s fastmcp -y
echo "deployed $sha"
