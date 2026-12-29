# [triage floor](https://sites.wisp.place/fastmcp-triage.prefect.io/triage-floor/)

a live picture of [FastMCP](https://github.com/PrefectHQ/fastmcp)'s open issues and pull
requests, who is working on each, and what triage is doing about them. the page reads
public atproto records that this repository publishes, so it never calls GitHub's API and
new data never needs a deploy. the sections and their names come with those records, from
[`sections.toml`](../.github/agentic/sections.toml), so renaming one there renames it here.

**live:** [sites.wisp.place/fastmcp-triage.prefect.io/triage-floor](https://sites.wisp.place/fastmcp-triage.prefect.io/triage-floor/)

## develop

there is no build step. from this directory:

```sh
python3 -m http.server 8765 --directory site  # run it on live data
DRY_RUN=1 bash deploy.sh                      # build the copy a deploy would publish
```

merging a change to `main` deploys it.

## license

[Apache 2.0](../LICENSE)
