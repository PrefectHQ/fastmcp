<!-- Written by `python -m flows.jobs` from jobs.toml. Edit that file. -->

# what runs

Every job triage has, what starts it, what it may change, and who acts next. The
settings in backticks are keys of the `fastmcp_triage_config` variable on Prefect
Cloud, all listed in [settings](settings.md), unless the text says otherwise.

## on Prefect Cloud

### intake

Decides which issues need a look, starts an item run for each, and labels from what comes back.

- **runs as:** `fastmcp-triage-intake`
- **starts:** An issue is opened, reopened or edited, or a ready pull request that names an issue changes. A maintainer's own pull request doesn't start it.
- **changes:** Labels, and closes issues from people maintainers have denounced (`github_writes`: `labels`, `ignore`).
- **next:** The item runs. A failed run is started again by the health check.

### item

Reads one issue and its pull requests, reproduces the bug or runs the pull request's tests with and without the change, and has a second agent try to refute the outcome.

- **runs as:** `fastmcp-triage-item`
- **starts:** Intake, once per issue.
- **changes:** Nothing.
- **next:** An issue that needs a person keeps `needs:triage`, and the hourly pass settles it.

### pr-review

Tries to find what is wrong with a pull request.

- **runs as:** `fastmcp-pr-review`
- **starts:** A new commit on a ready pull request, or the health check when one's latest commit has had no review for an hour.
- **changes:** Posts a comment-only review (`pr_review`).
- **next:** The pull request's author fixes or answers the findings.

### backlog

Decides what should happen to each item nothing else is moving, and has a second agent argue against each decision. A library fix it would merge has to fail its own tests on main and pass them on the pull request. An item closes unless it earns its place. The further over its goals the backlog is, the more it takes on and the stronger the case for keeping an item has to be. It looks again at anything it closed once someone replies.

- **runs as:** `fastmcp-stack-backlog`
- **starts:** Hourly, at :40.
- **changes:** When the second agent agrees, closes and reopens issues and pull requests, assigns authors, and asks authors and reporters for what is missing (`github_writes`: `backlog`).
- **next:** The digest asks the maintainer about the merges it recommends.

### digest

Writes the maintainer's Slack message: any mistake triage made, and every question that waits on an answer.

- **runs as:** `fastmcp-stack-digest`
- **starts:** Every day at 8am Chicago time, and on weekdays at 11:30am and 2:30pm for anything that can't wait.
- **changes:** Nothing.
- **next:** The maintainer.

### waiting

Finds conversations where someone outside the project had the last word, and has an agent say whether a real person is waiting on a maintainer's answer. On the lead maintainer's own pull requests it also finds teammates' comments, and problems reported by people the project vouches for.

- **runs as:** `fastmcp-waiting`
- **starts:** Hourly, at :10. It looks only on weekdays from 9am to 5pm Chicago time.
- **changes:** Nothing on GitHub (`waiting` turns it on).
- **next:** The maintainer, who gets a Slack mention naming the person and the question.

### health

Starts intake again for an issue whose state changed after the hand-off, whose run failed or whose event was missed, and starts missed pull request reviews. Then checks that every job here ran and that nothing is stuck.

- **runs as:** `fastmcp-triage-health`
- **starts:** Hourly, at :20.
- **changes:** Nothing itself.
- **next:** Intake and the pull request reviewer. Problems go to Slack in Chicago office hours, and again each day they are still there.

### memory-sync

Indexes changed issues, pull requests and comments so agents can search them, and updates the contributor graph from new merges.

- **runs as:** `triage-memory-sync`
- **starts:** Every 30 minutes.
- **changes:** Nothing on GitHub.
- **next:** Nobody.

## on GitHub Actions

### issue-link-gate

Closes an outside pull request until its author is assigned to an issue it fixes, and reopens it once they are.

- **runs as:** [require-issue-link.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/require-issue-link.yml)
- **starts:** A pull request opens or changes, an issue is assigned, and hourly for every open pull request.
- **changes:** Labels, comments on, closes and reopens pull requests (`ENFORCE_ISSUE_LINK` in the workflow).
- **next:** The backlog pass or a maintainer assigns the author.

### contributor-ci

Lets CI run on a new contributor's pull request, unless it changes something under `.github/`.

- **runs as:** [approve-contributor-ci.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/approve-contributor-ci.yml)
- **starts:** Every 30 minutes.
- **changes:** Approves held workflow runs.
- **next:** A maintainer approves the ones that touch `.github/`. The health check names them after 6 hours.

### labels

Adds the type and the languages, and asks for any part the format requires.

- **runs as:** [label.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/label.yml)
- **starts:** An issue is opened or edited, or a pull request opens or changes.
- **changes:** Labels, and comments once when a part is missing.
- **next:** The author adds what is missing. Release notes are grouped by these labels.

### unanswered-issues

Closes an issue 7 days after its reporter was asked for a reproduction and didn't answer. A reply reopens it. It also asks a contributor who has done nothing about an issue for 2 days, and unassigns them 3 days later without an answer, so triage or someone else can take it.

- **runs as:** [close-unanswered-issues.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/close-unanswered-issues.yml)
- **starts:** Daily at 9:00 UTC, and on each comment.
- **changes:** Comments on, closes and reopens issues, and removes assignees.
- **next:** The reporter, if they disagree. An issue that lost its assignee goes back to the backlog pass.

### floor-feed

Publishes the public records the triage floor is drawn from.

- **runs as:** [triage-floor-feed.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/triage-floor-feed.yml)
- **starts:** An issue or pull request changes, and twice an hour.
- **changes:** Nothing on GitHub.
- **next:** Nobody.
