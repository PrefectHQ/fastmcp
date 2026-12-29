# fastmcp triage

the automation that triages [FastMCP](https://github.com/PrefectHQ/fastmcp)'s issues and
pull requests. it runs as Python flows on Prefect Cloud, and every run checks out a
pinned commit of this repository.

**live:** the [triage floor](https://sites.wisp.place/fastmcp-triage.prefect.io/triage-floor/) shows open
work, what triage decided about it, and who holds it.

## use

triage reads each new issue and outside pull request, tries to reproduce bugs, runs a
contribution's tests before and after the change, and has a second model try to refute
its conclusion before anything is posted. it labels, posts comment-only reviews, and
assigns authors whose fixes hold up. it never merges, and anything it isn't sure about
waits for a maintainer.

its [settings](docs/settings.md) take effect without a deploy, and `github_writes` turns
each kind of GitHub write on, off, or to a dry run.

## develop

from this directory, with no Cloud credentials:

```sh
uv sync --locked                 # install
uv run pytest -q                 # test
uv run ruff check . && uv run ruff format --check . && uv run ty check  # lint and type check
uv run python -m flows.plans     # rebuild the generated plans after changing an agent's model or prompt
uv run python -m flows.jobs      # rebuild docs/jobs.md after changing jobs.toml
uv run python -m flows.settings  # rebuild docs/settings.md after changing a setting
```

production installs the exact versions in `uv.lock`: the deploy writes them into every
deployment and code node. to change a version, change the lockfile (`uv lock --upgrade`) and
deploy.

to see what a pull request's version of the backlog pass would decide, run
[preview agentic triage](https://github.com/PrefectHQ/fastmcp/actions/workflows/preview-agentic.yml)
with its number and a few open items. it answers on the pull request and changes nothing else.
the branch has to be in this repository.

merging doesn't deploy. run [deploy agentic triage](https://github.com/PrefectHQ/fastmcp/actions/workflows/deploy-agentic.yml)
to deploy the tip of `main`, or pass an older commit as `ref` to roll back.

to cut a job, delete its file in `code-plans/` or its entry in `prefect.yaml`. the next deploy
pauses it and keeps its run history. putting it back starts it again.

## docs

- [what runs](docs/jobs.md): every job, what starts it, what it may change and who acts next
- [settings](docs/settings.md): every setting, its default and what it does
- [maintenance and automation](https://gofastmcp.com/development/contributing#maintenance-and-automation):
  what a contributor sees of this

how each part works is in its module docstring.

## license

[Apache 2.0](../../LICENSE)
