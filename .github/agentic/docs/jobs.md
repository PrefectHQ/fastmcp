<!-- Written by `python -m flows.jobs` from jobs.toml. Edit that file. -->

# what runs

Every job triage has, what starts it, what it may change, and who acts next. The
settings in backticks are keys of the `fastmcp_triage_config` variable on Prefect
Cloud, all listed in [settings](settings.md), unless the text says otherwise.

## on Prefect Cloud

### intake

Decides which issues need a look, starts an item run for each, and labels and assigns from what comes back.

- **runs as:** `fastmcp-triage-intake`
- **starts:** An issue is opened, reopened or edited, or a ready pull request that names an issue changes. A maintainer's own pull request doesn't start it.
- **changes:** Labels, assigns the author of a fix the issue-link check closed, and closes issues from people maintainers have denounced (`github_writes`: `labels`, `assign`, `ignore`).
- **next:** The item runs. A failed run is started again by follow-through.

### item

Reads one issue and its pull requests, reproduces the bug or runs the pull request's tests with and without the change, and has a second agent try to refute the outcome.

- **runs as:** `fastmcp-triage-item`
- **starts:** Intake, once per issue.
- **changes:** Posts a comment-only review on a contributor's pull request (`publish_reviews` in the intake automation).
- **next:** An issue that needs a person keeps `needs:triage` and a recorded next step, which the digest and the floor read.

### pr-review

Tries to find what is wrong with a pull request.

- **runs as:** `fastmcp-pr-review`
- **starts:** A new commit that changes what a maintainer's ready pull request does, or follow-through when any ready pull request's latest commit has had no review for an hour.
- **changes:** Posts a comment-only review (`pr_review`).
- **next:** The pull request's author fixes or answers the findings.

### follow-through

Sends an issue back through intake when its state changed after the hand-off, its run failed or its event was missed, and starts missed pull request reviews.

- **runs as:** `fastmcp-triage-follow-through`
- **starts:** Hourly, at :45.
- **changes:** Nothing itself.
- **next:** Intake and the pull request reviewer.

### backlog

Decides what should happen to each item nothing else is moving, and has a second agent argue against each decision. The further over its goals the backlog is, the more it takes on and the more readily it closes what nothing shows is needed now. It looks again at anything it closed once someone replies.

- **runs as:** `fastmcp-stack-backlog`
- **starts:** Hourly, at :40.
- **changes:** Closes and reopens issues and pull requests, assigns authors, tells them what to change, asks reporters for what is missing and flags duplicates when the second agent agrees (`github_writes`: `backlog`).
- **next:** The digest asks the maintainer about the rest: merges, closes and open questions.

### fix-batch

Asks of each ready library fix whether the project wants it, proves it with a test of its own, and runs the proven ones together.

- **runs as:** `fastmcp-fix-batch`
- **starts:** Every day at 7am Chicago time.
- **changes:** Nothing.
- **next:** The digest posts the batch, and the maintainer says yes or no.

### fixes

Writes the fixes the backlog pass decided on and a second agent agreed to, longest-waiting first, as many as fit under the goal for open pull requests. Each needs a test that fails on main and passes with the fix, which code checks.

- **runs as:** `fastmcp-fixes`
- **starts:** Hourly, at :25.
- **changes:** Nothing itself.
- **next:** The open-fixes job opens a pull request for each one that passed.

### digest

Writes the maintainer's Slack message: the fix batch, any mistake triage made, and every question that waits on an answer.

- **runs as:** `fastmcp-stack-digest`
- **starts:** Every day at 8am Chicago time, and on weekdays at 11:30am and 2:30pm for anything that can't wait.
- **changes:** Nothing.
- **next:** The maintainer.

### goals

Compares how much is open with the goals in `.github/goals.json`. When a goal has been missed for most of 12 hours, an agent works out why.

- **runs as:** `fastmcp-goals`
- **starts:** Hourly, at :55.
- **changes:** Nothing.
- **next:** Undecided items go to the front of the backlog pass, and the digest opens with what the agent found.

### waiting

Finds conversations where someone outside the project had the last word, and has an agent say whether a real person is waiting on a maintainer's answer.

- **runs as:** `fastmcp-waiting`
- **starts:** Hourly, at :10. It looks only on weekdays from 9am to 5pm Chicago time.
- **changes:** Nothing on GitHub (`waiting` turns it on).
- **next:** The maintainer, who gets a Slack mention naming the person and the question.

### health

Checks that every job here ran and that no open item was dropped.

- **runs as:** `fastmcp-triage-health`
- **starts:** Hourly, at :20.
- **changes:** Nothing.
- **next:** Problems go to Slack in Chicago office hours, and again each day they are still there.

### memory-sync

Indexes changed issues, pull requests and comments so agents can search them, and updates the contributor graph from new merges.

- **runs as:** `triage-memory-sync`
- **starts:** Every 30 minutes.
- **changes:** Nothing on GitHub.
- **next:** Nobody.

### stats

Counts downloads for the status page.

- **runs as:** `fastmcp-stats`
- **starts:** Daily, at 10:15 UTC.
- **changes:** Nothing.
- **next:** Nobody.

### contributor-reassess

Works out every contributor's standing again.

- **runs as:** `contributor-reassess`
- **starts:** By hand, after the contributor graph's rules change.
- **changes:** Nothing on GitHub.
- **next:** Nobody.

## on GitHub Actions

### open-fixes

Opens a pull request for each finished fix, and closes one of triage's own that a review or the fix batch turned down.

- **runs as:** [open-triage-fixes.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/open-triage-fixes.yml)
- **starts:** Hourly, at :55.
- **changes:** Pushes `triage-fix-` branches and opens and closes their pull requests, as Marvin.
- **next:** CI, the pull request reviewer and the fix batch judge it, and the maintainer merges it.

### issue-link-gate

Closes an outside pull request until its author is assigned to an issue it fixes, and reopens it once they are.

- **runs as:** [require-issue-link.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/require-issue-link.yml)
- **starts:** A pull request opens or changes, an issue is assigned, and hourly for events GitHub never delivered.
- **changes:** Labels, comments on, closes and reopens pull requests (`ENFORCE_ISSUE_LINK` in the workflow).
- **next:** The backlog pass, intake or a maintainer assigns the author.

### contributor-ci

Lets CI run on a new contributor's pull request, unless it changes something under `.github/`.

- **runs as:** [approve-contributor-ci.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/approve-contributor-ci.yml)
- **starts:** Every 30 minutes.
- **changes:** Approves held workflow runs.
- **next:** A maintainer approves the ones that touch `.github/`. The health check names them after 6 hours.

### issue-labels

Adds the issue's type and language, and asks for any part the issue form requires.

- **runs as:** [label-issue-type.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/label-issue-type.yml)
- **starts:** An issue is opened or edited.
- **changes:** Labels, and comments once when a part is missing.
- **next:** The reporter adds what is missing.

### pr-labels

Adds the pull request's type and language.

- **runs as:** [label-pr-type.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/label-pr-type.yml)
- **starts:** A pull request opens or changes.
- **changes:** Labels.
- **next:** Nobody. Release notes are grouped by these labels.

### unanswered-issues

Closes an issue 3 days after it was flagged as a duplicate, or 7 days after a maintainer asked for a reproduction, when nobody answered. A reply reopens it. It also unassigns a contributor who has done nothing about an issue for 14 days, so triage or someone else can take it.

- **runs as:** [close-unanswered-issues.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/close-unanswered-issues.yml)
- **starts:** Daily at 9:00 UTC, and on each comment.
- **changes:** Comments on, closes and reopens issues, and removes assignees.
- **next:** The reporter, if they disagree. An issue that lost its assignee goes back to the backlog pass.

### resolved-reviews

Folds away review comments that are resolved.

- **runs as:** [minimize-resolved-reviews.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/minimize-resolved-reviews.yml)
- **starts:** A review or comment on a pull request.
- **changes:** Hides comments.
- **next:** Nobody.

### backlog-history

Records how many issues and pull requests are open, for the status page and the goals check.

- **runs as:** [backlog-status.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/backlog-status.yml)
- **starts:** Twice an hour.
- **changes:** Nothing on GitHub.
- **next:** The goals check reads it.

### floor-feed

Publishes the public records the triage floor is drawn from.

- **runs as:** [triage-floor-feed.yml](https://github.com/PrefectHQ/fastmcp/actions/workflows/triage-floor-feed.yml)
- **starts:** An issue or pull request changes, and twice an hour.
- **changes:** Nothing on GitHub.
- **next:** Nobody.
