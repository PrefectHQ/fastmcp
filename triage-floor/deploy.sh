#!/usr/bin/env bash
# Deploy site/ to wisp as fastmcp-triage.prefect.io/triage-floor, stamped with the commit.
#
# wisp serves every file with max-age=600, so each module and stylesheet URL
# gets ?v=<short sha> and the legend shows the sha: a phone can't mix old and
# new files, and anyone can tell which version they're looking at.
#
# Needs a clean tree (the stamp must name the code that ships) and
# WISPCTL_APP_PASSWORD in the environment. DRY_RUN=1 builds the stamped copy,
# prints where it is and deploys nothing.
set -euo pipefail
cd "$(dirname "$0")"
[ -z "$(git status --porcelain -- site)" ] || { echo "site/ has uncommitted changes" >&2; exit 1; }
[ -n "${DRY_RUN:-}" ] || : "${WISPCTL_APP_PASSWORD:?set WISPCTL_APP_PASSWORD}"
sha=$(git rev-parse --short HEAD)
out=$(mktemp -d)
[ -n "${DRY_RUN:-}" ] || trap 'rm -rf "$out"' EXIT
cp -R site/. "$out/"
for f in "$out"/*.js "$out"/map/*.js "$out"/history/*.js; do sed -i.bak -E "s#from \"(\.\.?)/([a-z-]+)\.js\"#from \"\1/\2.js?v=$sha\"#g" "$f"; done
sed -i.bak -E -e "s#href=\"\./style\.css\"#href=\"./style.css?v=$sha\"#" -e "s#src=\"\./floor\.js\"#src=\"./floor.js?v=$sha\"#" "$out/map/index.html"
sed -i.bak -E "s#\./measured\.json#./measured.json?v=$sha#" "$out/model.js"
sed -i.bak -E \
  -e "s#href=\"\./style\.css\"#href=\"./style.css?v=$sha\"#" \
  -e "s#src=\"\./(main|world)\.js\"#src=\"./\1.js?v=$sha\"#" \
  -e "s#<span id=\"build\" class=\"build\">dev</span>#<span id=\"build\" class=\"build\">$sha</span>#" \
  "$out/index.html" "$out/history/index.html"
rm -f "$out"/*.bak "$out"/map/*.bak "$out"/history/*.bak
grep -q "class=\"build\">$sha<" "$out/index.html" || { echo "build stamp not written" >&2; exit 1; }
if [ -n "${DRY_RUN:-}" ]; then echo "$out"; exit 0; fi
WISPCTL_NO_KEYCHAIN=1 WISPCTL_NO_PROGRESS=1 WISPCTL_NO_BROWSER=1 wispctl deploy fastmcp-triage.prefect.io -p "$out" -s triage-floor -y
echo "deployed $sha"
