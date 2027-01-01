# [triage floor](https://sites.wisp.place/prefect.io/fastmcp/floor/)

a live picture of [FastMCP](https://github.com/PrefectHQ/fastmcp)'s open issues and pull
requests, who is working on each, and what triage is doing about them. the page reads
public atproto records that this repository publishes, so it never calls GitHub's API and
new data never needs a deploy. the sections and their names come with those records, from
[`sections.toml`](../.github/agentic/sections.toml), so renaming one there renames it here.

**live:** [sites.wisp.place/prefect.io/fastmcp/floor](https://sites.wisp.place/prefect.io/fastmcp/floor/)

## develop

it is one page of the [public site](../status-site/README.md), which holds the bar, colors and
font it shares with the other pages. from the root of the repository:

```sh
python3 -m http.server 8765 --directory "$(DRY_RUN=1 bash status-site/deploy.sh)"  # then open /floor/
```

merging a change to `main` deploys it.

## license

[Apache 2.0](../LICENSE)
