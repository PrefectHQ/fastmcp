"""The contributor graph: who a maintainer vouched for, kept as records in a private space.

The contributor graph page imports this module without Prefect installed.
"""

from __future__ import annotations

import logging
import re
from collections.abc import Callable, Iterable, Mapping
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from typing import Literal, Protocol
from urllib.parse import quote

import httpx
from pydantic import BaseModel, ConfigDict, Field, ValidationError

from flows.memory import PdsError, stamp, tid

# Who vouches for whom on fastmcp, and who they work with: a private graph.
#
# Modeled on mitchellh/vouch and tangled's `org.tangled.graph.vouch`. A vouch or
# denounce is an edge with who made it, when, why and evidence (issue and PR
# numbers). Nothing says what an edge means: standing is worked out when someone
# asks, from whatever edges are current, so a change of rule never rewrites data.
#
# Two record kinds, both append-only with TID keys, so every reversal stays:
#
# - `io.prefect.fastmcp.contributors.vouch`: subject (GitHub id and login), kind,
#   by (a maintainer's login, or "triage"), reason, evidence, createdAt, and an
#   optional expiresAt after which the edge no longer counts. The newest record
#   per (by, subject) is that edge's current state. Same fields as tangled's
#   record plus `by`, so the vouch half can be published later as a plain copy.
#   The kinds, and what triage does about each:
#   - vouch: trusted. Internal people and known good contributors. The issue-link
#     gate lets their PRs through, the burst guard skips them, and triage may
#     assign them without the new-account checks.
#   - skeptical: watched. Their PRs and issues go through as anyone's, but triage
#     never assigns them on its own, never exempts them from anything, reviews
#     their PRs at the heavy tier, and the digest flags them.
#   - denounce: ignored. The gate closes their PRs and triage closes their issues
#     without a comment or a model run. A maintainer reopening one overrides it.
#   - retract withdraws an edge; hold means triage looked and found nothing
#     either way (most often: new here).
# - `io.prefect.fastmcp.contributors.affiliation`: subject, org, source (a public
#   GitHub org membership or the profile's company field), present, observedAt.
#   Used only to weigh contributions. Never published.
#
# A maintainer's edge always outweighs triage's: triage's edges only speak for
# people no maintainer has said anything about. Triage writes only what
# deterministic evidence supports, from what maintainers already did: a vouch for
# write access or a steady record of merges; a vouch for a while after a
# maintainer merges someone's PR, so a newcomer whose first fix landed isn't
# gated like a stranger; skepticism for a while when their record shows a burst
# or fast-following other people's fresh issues. It never denounces; maintainers do that on the
# contributor graph page or through the `contributor-vouch` flow.
#
# The records live in their own private space (a memberspace with every publish
# flag off) owned by the authority account on the zds PDS in Prefect's GCP
# project; flows sign in as that account with an app password. The space is
# created on first use. `fastmcp_triage_config.vouch` holds the switch and the
# account: `{"vouch": {"mode": "on", "pds": ..., "authority": ..., "handle": ...}}`.

SPACE_TYPE = "io.prefect.fastmcp.contributors"
VOUCH = "io.prefect.fastmcp.contributors.vouch"
AFFILIATION = "io.prefect.fastmcp.contributors.affiliation"
TRIAGE = "triage"
REPOSITORY = "PrefectHQ/fastmcp"
MAX_EVIDENCE = 10  # tangled's limit
MAX_REASON = 256
REFRESH_AFTER = timedelta(days=30)
PASSWORD_BLOCK = "zds-sec-authority-app-password"

Kind = Literal["vouch", "skeptical", "denounce", "retract", "hold"]
StandingName = Literal["vouched", "skeptical", "denounced", "unknown"]
# Strongest first: when several current edges disagree, the first kind here wins.
PRECEDENCE: tuple[str, ...] = ("denounce", "skeptical", "vouch")
STANDING_OF = {"denounce": "denounced", "skeptical": "skeptical", "vouch": "vouched"}
# What makes triage skeptical of someone: volume no person keeps up, and racing
# other people's fresh issues. The other reasons only keep triage from vouching
# for good: "short" means new here; "prebaked" (an issue, then the fix minutes
# later) is what the issue-link gate asks every contributor to do; "rejected"
# counts the gate's own closes.
RED_FLAGS: tuple[str, ...] = ("burst", "fast-follow")
Tier = Literal["maintainer", "mcp-spec", "mcp-host", "downstream", "other"]
TIERS: tuple[str, ...] = ("maintainer", "mcp-spec", "mcp-host", "downstream", "other")

# GitHub org login -> tier lives only in the config Variable, never in code:
# `{"vouch": {"orgs": {"some-org": "mcp-host"}}}`. Unlisted orgs are "other".


class VouchConfig(BaseModel):
    model_config = ConfigDict(extra="ignore", frozen=True)
    mode: Literal["off", "on"] = "off"
    pds: str | None = None
    authority: str | None = None  # the space owner's DID
    handle: str | None = None
    orgs: dict[str, Tier] = Field(default_factory=dict)
    # Affiliation lookups per sync run, so a backfill can't eat the token's budget.
    refresh_per_run: int = Field(default=100, ge=0, le=1000)
    # What a contributor's record must show before triage vouches. Write
    # access is enough on its own; everyone else needs all of these.
    min_merge_weeks: int = Field(default=3, ge=1)  # merges in this many ISO weeks
    min_span_days: int = Field(default=30, ge=0)  # first to last merge
    burst_per_day: int = Field(default=15, ge=1)  # issues + PRs opened in one day
    prebaked_minutes: int = Field(default=10, ge=0)  # own issue, then PR this fast
    fast_follow_hours: int = Field(default=6, ge=0)  # PR on someone else's new issue
    assess_per_run: int = Field(default=40, ge=0, le=500)
    # A merged PR with no red flags earns a vouch that runs this long past the
    # newest merge, so someone whose fix a maintainer just merged isn't gated
    # like a stranger. 0 turns it off (they stay held until their record is steady).
    merge_vouch_days: int = Field(default=90, ge=0, le=730)
    # How long triage stays skeptical of someone after it last saw a red flag.
    skeptical_days: int = Field(default=180, ge=1, le=730)
    burst_skeptical_days: int = Field(default=30, ge=1, le=365)


def vouch_config(raw: object) -> VouchConfig:
    value = raw.get("vouch") if isinstance(raw, dict) else None
    try:
        return VouchConfig.model_validate(value or {})
    except ValidationError:
        return VouchConfig()


def subject(user: dict) -> dict:
    return {"id": int(user["id"]), "login": str(user["login"])}


def vouch_record(
    user: dict,
    kind: Kind,
    by: str,
    now: datetime,
    reason: str = "",
    evidence: Iterable[int] = (),
    merged: Iterable[int] | None = None,
    expires: datetime | None = None,
) -> dict:
    numbers = sorted(set(evidence))
    record = {
        "$type": VOUCH,
        "subject": subject(user),
        "kind": kind,
        "by": by.lower(),
        "evidence": numbers[-MAX_EVIDENCE:],
        "createdAt": stamp(now),
    }
    if reason:
        record["reason"] = reason[:MAX_REASON]
    if expires is not None:
        if expires <= now:
            raise ValueError("a vouch can't expire before it is made")
        record["expiresAt"] = stamp(expires)
    if merged is not None:
        # Every merged PR counted so far, so a late or out-of-order merge is
        # still told apart from one already counted. Private; dropped on export.
        record["merged"] = sorted(set(merged))
    return record


def affiliation_record(
    user: dict, org: str, source: str, present: bool, now: datetime
) -> dict:
    return {
        "$type": AFFILIATION,
        "subject": subject(user),
        "org": org,
        "source": source,
        "present": present,
        "observedAt": stamp(now),
    }


# ---------- reading: the graph and a person's standing ----------


@dataclass
class Person:
    id: int
    login: str
    edges: dict[str, dict] = field(default_factory=dict)  # by -> newest record
    affiliations: dict[tuple[str, str], dict] = field(default_factory=dict)
    history: list[dict] = field(default_factory=list)


class Graph:
    """Every record, folded into current edges per person. Pure: no I/O."""

    def __init__(self, records: Iterable[tuple[str, dict]]) -> None:
        self.people: dict[int, Person] = {}
        self._logins: dict[str, int] = {}
        # TID keys sort by time, so a stable sort on them replays the log.
        for _, record in sorted(records, key=lambda row: row[0]):
            who = record.get("subject") or {}
            if "id" not in who:
                continue
            person = self.people.setdefault(
                int(who["id"]), Person(int(who["id"]), who.get("login", ""))
            )
            person.login = who.get("login") or person.login
            if record.get("$type") == VOUCH:
                person.edges[str(record["by"]).lower()] = record
                person.history.append(record)
            elif record.get("$type") == AFFILIATION:
                person.affiliations[(record["org"], record["source"])] = record

        # Only each person's newest login resolves, and the newest holder of
        # a login wins, so a rename never lends one account's edges to another.
        newest: dict[str, tuple[str, int]] = {}
        for person in self.people.values():
            seen = max(
                [r["createdAt"] for r in person.history]
                + [r["observedAt"] for r in person.affiliations.values()],
                default="",
            )
            key = person.login.lower()
            if key not in newest or seen > newest[key][0]:
                newest[key] = (seen, person.id)
        self._logins = {key: person_id for key, (_, person_id) in newest.items()}

    def find(self, login: str) -> Person | None:
        key = self._logins.get(login.lower())
        return self.people.get(key) if key is not None else None

    def triage_edge(self, person_id: int) -> dict | None:
        person = self.people.get(person_id)
        return person.edges.get(TRIAGE) if person else None

    def last_observed(self, person_id: int) -> datetime | None:
        person = self.people.get(person_id)
        if not person or not person.affiliations:
            return None
        return max(_parse(r["observedAt"]) for r in person.affiliations.values())

    def standing(
        self,
        login: str,
        orgs: Mapping[str, str] | None = None,
        now: datetime | None = None,
        person_id: int | None = None,
    ) -> dict:
        """What the graph says about `login`, for an agent or a maintainer.

        Given `person_id` (the GitHub account id), only that account counts,
        whatever login it or anyone else has had; the issue-link gate asks
        this way so a reused login never inherits someone else's vouch.

        A maintainer's current edges outweigh triage's; triage's count only
        when no maintainer has a current edge. Among the edges that count, the
        strongest kind wins: denounce, then skeptical, then vouch. denounced
        means ignored, skeptical means watched, vouched means trusted, unknown
        means nothing current. An edge past its expiresAt is not current.
        `until` is when the deciding edges run out, or None when one never does.
        `decided_by` names whose edges decided it. Write access is not stored
        here; callers check it live.
        """
        person = self.find(login) if person_id is None else self.people.get(person_id)
        if person is None:
            return {
                "login": login,
                "standing": "unknown",
                "vouched_by": [],
                "skeptical_by": [],
                "denounced_by": [],
                "orgs": [],
            }
        current = current_edges(person, now or datetime.now(UTC))
        people = {by: e for by, e in current.items() if by != TRIAGE}
        deciding = people or current
        kind = next(
            (k for k in PRECEDENCE if any(e["kind"] == k for e in deciding.values())),
            None,
        )
        standing = STANDING_OF.get(kind, "unknown") if kind else "unknown"

        def by_kind(name: str) -> list[str]:
            return sorted(by for by, e in current.items() if e["kind"] == name)

        vouched = by_kind("vouch")
        denounced = by_kind("denounce")
        winners = [e for e in deciding.values() if e["kind"] == kind]
        merged = current.get(TRIAGE, {})
        affiliations = sorted(
            {r["org"] for r in person.affiliations.values() if r.get("present")}
        )
        tiers = {org.lower(): tier for org, tier in (orgs or {}).items()}
        ranked = sorted(
            (
                {"org": org, "tier": tiers.get(org.lower(), "other")}
                for org in affiliations
            ),
            key=lambda row: TIERS.index(row["tier"]),
        )
        ends = [str(e.get("expiresAt") or "") for e in winners]
        return {
            "login": person.login,
            "standing": standing,
            "until": max(ends) if ends and all(ends) else None,
            "decided_by": "maintainer" if people else TRIAGE if kind else None,
            "reason": "; ".join(
                f"{e['by']}: {e['reason']}" for e in winners if e.get("reason")
            )[:MAX_REASON],
            "vouched_by": vouched,
            "skeptical_by": by_kind("skeptical"),
            "denounced_by": denounced,
            "merged_prs": len(merged.get("merged", merged.get("evidence", [])))
            if merged.get("kind") == "vouch"
            else 0,
            "evidence": sorted(
                {n for e in current.values() for n in e.get("evidence", [])}
            )[-MAX_EVIDENCE:],
            "orgs": ranked,
            "tier": ranked[0]["tier"] if ranked else None,
            "reversals": _reversals(person.history),
            "held": person.edges.get(TRIAGE, {}).get("reason")
            if person.edges.get(TRIAGE, {}).get("kind") == "hold"
            else None,
        }


def lapsed(edge: dict, now: datetime) -> bool:
    """Whether an edge has run past its expiresAt."""
    ends = edge.get("expiresAt")
    return bool(ends) and _parse(ends) <= now


def current_edges(person: Person, now: datetime) -> dict[str, dict]:
    """The edges that count right now: no retracts, holds or lapsed edges."""
    return {
        by: edge
        for by, edge in person.edges.items()
        if edge["kind"] not in ("retract", "hold") and not lapsed(edge, now)
    }


def _reversals(history: list[dict]) -> int:
    """How many times an edge changed kind (vouch to denounce, vouch to retract)."""
    last: dict[str, str] = {}
    count = 0
    for record in history:
        by = str(record["by"]).lower()
        if last.get(by) is not None and last[by] != record["kind"]:
            count += 1
        last[by] = record["kind"]
    return count


def _parse(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


# ---------- writing: what triage adds from what it sees ----------


FIXES = re.compile(
    r"(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s*"
    r"(?:https://github\.com/PrefectHQ/fastmcp/issues/|#)(\d+)",
    re.IGNORECASE,
)


def _is_bot(user: dict) -> bool:
    return user.get("type") == "Bot" or str(user.get("login", "")).endswith("[bot]")


def merged_authors(items: Iterable[dict]) -> dict[int, tuple[dict, set[int]]]:
    """Authors of merged PRs among `items`, with the PR numbers."""
    found: dict[int, tuple[dict, set[int]]] = {}
    for item in items:
        user = item.get("user") or {}
        if not (item.get("pull_request") or {}).get("merged_at"):
            continue
        if _is_bot(user) or "id" not in user:
            continue
        found.setdefault(int(user["id"]), (user, set()))[1].add(int(item["number"]))
    return found


def fixes(item: dict) -> set[int]:
    return {int(n) for n in FIXES.findall(item.get("body") or "")}


def assess(
    items: list[dict], issues: Callable[[int], dict | None], config: VouchConfig
) -> tuple[list[int], list[str]]:
    """A contributor's merged PR numbers, and why triage would hold off.

    `items` are the issues and PRs this person opened; `issues` looks up any
    issue by number. Merge count alone is easy to farm, so it counts for
    nothing here. Triage asks instead whether the work came steadily over
    time, at a human pace, and on problems that were not staged for it:

    - short: merges in fewer than `min_merge_weeks` weeks, or under
      `min_span_days` from first to last
    - burst: more than `burst_per_day` issues and PRs opened in one day
    - prebaked: most PRs fix an issue the same person opened minutes before
    - fast-follow: most PRs land on someone else's issue within hours of it
      being opened
    - rejected: more PRs closed unmerged than merged
    """
    prs = [i for i in items if i.get("pull_request")]
    merged = [p for p in prs if p["pull_request"].get("merged_at")]
    numbers = sorted(int(p["number"]) for p in merged)
    reasons: list[str] = []
    if merged:
        stamps = [_parse(p["pull_request"]["merged_at"]) for p in merged]
        weeks = {stamp.isocalendar()[:2] for stamp in stamps}
        if (
            len(weeks) < config.min_merge_weeks
            or (max(stamps) - min(stamps)).days < config.min_span_days
        ):
            reasons.append("short")
    days: dict[str, int] = {}
    for item in items:
        day = str(item.get("created_at", ""))[:10]
        days[day] = days.get(day, 0) + 1
    if days and max(days.values()) > config.burst_per_day:
        reasons.append("burst")
    prebaked = fast = 0
    for pr in prs:
        opened = _parse(pr["created_at"])
        for number in fixes(pr):
            issue = issues(number)
            if not issue or issue.get("pull_request"):
                continue
            lag = (opened - _parse(issue["created_at"])).total_seconds()
            mine = (issue.get("user") or {}).get("login") == (pr.get("user") or {}).get(
                "login"
            )
            if mine and 0 <= lag <= config.prebaked_minutes * 60:
                prebaked += 1
                break
            if not mine and 0 <= lag <= config.fast_follow_hours * 3600:
                fast += 1
                break
    if prs and prebaked * 2 > len(prs):
        reasons.append("prebaked")
    if prs and fast >= 2 and fast * 2 >= len(prs):
        reasons.append("fast-follow")
    closed = sum(
        1
        for p in prs
        if p.get("state") == "closed" and not p["pull_request"].get("merged_at")
    )
    if closed > len(merged):
        reasons.append("rejected")
    return numbers, reasons


def decide(
    graph: Graph,
    user: dict,
    numbers: list[int],
    reasons: list[str],
    maintainer: bool,
    now: datetime,
    config: VouchConfig | None = None,
    newest_merge: datetime | None = None,
) -> dict | None:
    """The triage edge to write for `user`, or None when it already says so.

    - write access: a vouch on its own;
    - a red flag (burst, fast-follow): skeptical for `skeptical_days`, naming
      the flags;
    - a clean, steady record: a vouch;
    - otherwise new here: a vouch for `merge_vouch_days` past the newest merge
      a maintainer made, or a hold once that has run out. A hold counts as no
      edge but lets the next run see that triage looked.
    """
    config = config or VouchConfig()
    edge = graph.triage_edge(int(user["id"])) or {}
    flags = [r for r in reasons if r in RED_FLAGS]
    expires: datetime | None = None
    kind: Kind
    if maintainer:
        kind, reason = "vouch", "write access"
    elif flags:
        kind, reason = "skeptical", "skeptical: " + ", ".join(flags)
        expires = now + timedelta(days=config.skeptical_days)
    elif not reasons:
        kind = "vouch"
        reason = f"{len(numbers)} merged PR{'s' if len(numbers) != 1 else ''}"
    elif (
        numbers
        and newest_merge is not None
        and config.merge_vouch_days
        and newest_merge + timedelta(days=config.merge_vouch_days) > now
    ):
        kind = "vouch"
        reason = f"new here; a maintainer merged #{max(numbers)}"
        expires = newest_merge + timedelta(days=config.merge_vouch_days)
    else:
        kind, reason = "hold", "held: " + ", ".join(reasons)
    # A merge vouch's end date follows from the merge, so a changed
    # `merge_vouch_days` rewrites it; skepticism's runs from when triage saw it.
    same_end = kind != "vouch" or edge.get("expiresAt") == (
        stamp(expires) if expires else None
    )
    if (
        edge.get("kind") == kind
        and edge.get("reason") == reason
        and set(numbers) <= set(edge.get("merged", []))
        and same_end
        and not lapsed(edge, now)
    ):
        return None
    return vouch_record(
        user,
        kind,
        TRIAGE,
        now,
        reason=reason,
        evidence=numbers,
        merged=set(numbers) | set(edge.get("merged", [])),
        expires=expires,
    )


def newest_merge(items: Iterable[dict]) -> datetime | None:
    """When the newest of these PRs was merged, or None if none was."""
    stamps = [
        _parse(i["pull_request"]["merged_at"])
        for i in items
        if (i.get("pull_request") or {}).get("merged_at")
    ]
    return max(stamps, default=None)


def burst_record(user: dict, found: dict, now: datetime, config: VouchConfig) -> dict:
    """Triage's skeptical edge for someone the burst guard just stopped.

    `found` is the burst guard's finding (`count` items in its window, the
    `crossing` item). Skepticism runs out on its own after
    `burst_skeptical_days`, and any maintainer's edge outweighs it.
    """
    count = int(found.get("count") or 0)
    crossing = found.get("crossing")
    return vouch_record(
        user,
        "skeptical",
        TRIAGE,
        now,
        reason=f"skeptical: burst ({count} issues and PRs at once)",
        evidence=[int(crossing)] if isinstance(crossing, int) else [],
        expires=now + timedelta(days=config.burst_skeptical_days),
    )


def needs_assessment(
    graph: Graph, authors: dict[int, tuple[dict, set[int]]]
) -> list[dict]:
    """Merge authors triage hasn't looked at since their newest merge."""
    due = []
    for person_id, (user, numbers) in sorted(authors.items()):
        edge = graph.triage_edge(person_id) or {}
        if not numbers <= set(edge.get("merged", [])):
            due.append(user)
    return due


COMPANY_ORG = re.compile(r"@([A-Za-z0-9-]{1,39})")


def observed_affiliations(user: dict, orgs: list[dict]) -> set[tuple[str, str]]:
    """(org, source) pairs public GitHub data shows for one user.

    Only two deterministic sources: public org memberships, and an `@org`
    mention in the profile's company field. Free-text company names are not
    guessed at.
    """
    found = {
        (str(org["login"]).lower(), "github_org") for org in orgs if org.get("login")
    }
    for match in COMPANY_ORG.findall(user.get("company") or ""):
        found.add((match.lower(), "profile_company"))
    return found


def affiliation_changes(
    graph: Graph, user: dict, seen: set[tuple[str, str]], now: datetime
) -> list[dict]:
    """Records for affiliations that appeared or went away since last time.

    A person with nothing to report gets one `present: false` marker so the
    refresh knows when it last looked.
    """
    person = graph.people.get(int(user["id"]))
    before = {
        key
        for key, r in (person.affiliations.items() if person else ())
        if r.get("present")
    }
    records = [
        affiliation_record(user, org, source, True, now)
        for org, source in sorted(seen - before)
    ] + [
        affiliation_record(user, org, source, False, now)
        for org, source in sorted(before - seen)
    ]
    if not records and (person is None or not person.affiliations):
        records.append(affiliation_record(user, "", "none", False, now))
    if not records:
        # Nothing changed: refresh the observation time on one record.
        org, source = sorted(before)[0] if before else ("", "none")
        records.append(affiliation_record(user, org, source, bool(before), now))
    return records


def due_for_refresh(graph: Graph, now: datetime, limit: int) -> list[int]:
    """People triage vouched for whose affiliations are missing or stale."""
    due = []
    for person_id, person in graph.people.items():
        if person.edges.get(TRIAGE, {}).get("kind") != "vouch":
            continue
        last = graph.last_observed(person_id)
        if last is None or now - last >= REFRESH_AFTER:
            due.append((last or datetime.min.replace(tzinfo=UTC), person_id))
    return [person_id for _, person_id in sorted(due)[:limit]]


# ---------- storage ----------


class Store(Protocol):
    def records(self) -> list[tuple[str, dict]]: ...

    def append(self, collection: str, record: dict) -> str: ...


class MemoryStore:
    """For tests and dry runs."""

    def __init__(self) -> None:
        self.rows: list[tuple[str, dict]] = []

    def records(self) -> list[tuple[str, dict]]:
        return list(self.rows)

    def append(self, collection: str, record: dict) -> str:
        rkey = tid()
        self.rows.append((rkey, {**record, "$type": collection}))
        return rkey


class SpaceStore:
    """The private space on the zds PDS, written and read as its owner.

    Uses zds's permissioned-space XRPC methods (com.atproto.space.*). Records
    never reach the account's public repo.
    """

    def __init__(
        self,
        config: VouchConfig,
        password: Callable[[], str],
        client: httpx.Client | None = None,
    ) -> None:
        if not (config.pds and config.authority and config.handle):
            raise PdsError("vouch config needs pds, authority and handle")
        self.config = config
        self.base = config.pds.rstrip("/") + "/xrpc/"
        self.space = f"at:space/{config.authority}/{SPACE_TYPE}/self"
        self._password = password
        self._client = client or httpx.Client(timeout=20)
        self._token: str | None = None

    def _auth(self) -> dict:
        if self._token is None:
            response = self._client.post(
                self.base + "com.atproto.server.createSession",
                json={"identifier": self.config.handle, "password": self._password()},
            )
            _check(response, "createSession")
            self._token = response.json()["accessJwt"]
        return {"Authorization": f"Bearer {self._token}"}

    def _call(
        self,
        verb: str,
        method: str,
        params: dict | None = None,
        json: dict | None = None,
    ) -> httpx.Response:
        """One XRPC call as the owner, signing in again once if the token ran out.

        Access tokens last minutes to hours; a long-lived process (the graph
        page) outlives many of them.
        """
        for attempt in range(2):
            response = self._client.request(
                verb, self.base + method, headers=self._auth(), params=params, json=json
            )
            if attempt == 0 and _expired(response):
                self._token = None
                continue
            return response
        return response

    def ensure_space(self) -> None:
        """Create the space if it isn't there: private, members only."""
        response = self._call(
            "GET", "com.atproto.space.getSpace", params={"space": self.space}
        )
        if response.status_code == 200:
            return
        response = self._call(
            "POST",
            "com.atproto.space.createSpace",
            json={
                "spaceType": SPACE_TYPE,
                "skey": "self",
                "policy": {"$type": "com.atproto.memberspace.policy"},
            },
        )
        _check(response, "space.createSpace")

    def records(self) -> list[tuple[str, dict]]:
        rows: list[tuple[str, dict]] = []
        for collection in (VOUCH, AFFILIATION):
            cursor = None
            for _ in range(1000):
                params = {
                    "space": self.space,
                    "repo": self.config.authority,
                    "collection": collection,
                    "limit": 100,
                }
                if cursor:
                    params["cursor"] = cursor
                response = self._call(
                    "GET", "com.atproto.space.listRecords", params=params
                )
                _check(response, "space.listRecords")
                body = response.json()
                for row in body.get("records", []):
                    rkey = row.get("rkey") or row["uri"].rsplit("/", 1)[-1]
                    rows.append((rkey, {**row["value"], "$type": collection}))
                cursor = body.get("cursor")
                if not cursor or not body.get("records"):
                    break
        return rows

    def append(self, collection: str, record: dict) -> str:
        rkey = tid()
        response = self._call(
            "POST",
            "com.atproto.space.createRecord",
            json={
                "space": self.space,
                "repo": self.config.authority,
                "collection": collection,
                "rkey": rkey,
                "record": {**record, "$type": collection},
            },
        )
        _check(response, "space.createRecord")
        return rkey


def _expired(response: httpx.Response) -> bool:
    """Whether the PDS refused the call because the access token ran out."""
    if response.status_code not in (400, 401):
        return False
    try:
        error = response.json().get("error")
    except ValueError:
        return response.status_code == 401
    return response.status_code == 401 or error in ("ExpiredToken", "InvalidToken")


def _check(response: httpx.Response, method: str) -> None:
    if response.status_code >= 400:
        # never put the body in the message: it can carry tokens
        raise PdsError(f"{method} failed with HTTP {response.status_code}")


# ---------- one sync step, as the memory sync runs it ----------


def contributor_items(read: Callable[[str], object], login: str) -> list[dict]:
    """Every issue and PR `login` opened here, from GitHub search.

    Search rejects a query that doesn't say issues or PRs, so each is its own.
    """
    found: list[dict] = []
    for kind in ("is:issue", "is:pr"):
        for page in range(1, 11):
            query = quote(f"repo:{REPOSITORY} {kind} author:{login}")
            result = read(f"search/issues?q={query}&per_page=100&page={page}")
            batch = result.get("items", []) if isinstance(result, dict) else []
            found.extend(batch)
            if len(batch) < 100:
                break
    return found


def sync_graph(
    store: Store,
    items: list[dict],
    read: Callable[[str], object],
    config: VouchConfig,
    now: datetime,
    complete: bool = False,
    maintainer: Callable[[str], bool] = lambda login: False,
    reassess: bool = False,
) -> dict:
    """Assess authors with new merges, then refresh some affiliations.

    `complete` means `items` is the whole repository (a backfill), so every
    author is assessed from it without another request. Otherwise each author
    due is looked up with search, up to `assess_per_run`. `reassess` assesses
    every merge author in `items` again, for when the rules change; only
    edges that come out different are written.
    """
    if isinstance(store, SpaceStore):
        store.ensure_space()
    graph = Graph(store.records())
    authors = merged_authors(items)
    due = (
        [user for _, (user, _) in sorted(authors.items())]
        if reassess
        else needs_assessment(graph, authors)
    )
    by_number = {int(i["number"]): i for i in items}

    def issue(number: int) -> dict | None:
        if number in by_number or complete:
            return by_number.get(number)
        found = read(f"repos/{REPOSITORY}/issues/{number}")
        by_number[number] = found if isinstance(found, dict) else {}
        return by_number[number] or None

    if complete:
        mine: dict[str, list[dict]] = {}
        for item in items:
            mine.setdefault((item.get("user") or {}).get("login", ""), []).append(item)
    else:
        due = due[: config.assess_per_run]
    written = held = skeptical = 0
    for user in due:
        try:
            own = (
                mine.get(user["login"], [])
                if complete
                else contributor_items(read, user["login"])
            )
            numbers, reasons = assess(own, issue, config)
            record = decide(
                graph,
                user,
                numbers,
                reasons,
                maintainer(user["login"]),
                now,
                config,
                newest_merge(own),
            )
        except (RuntimeError, ValueError, KeyError, OSError, httpx.HTTPError):
            continue
        if record:
            store.append(VOUCH, record)
            written += 1
            held += record["kind"] == "hold"
            skeptical += record["kind"] == "skeptical"
    if written:
        graph = Graph(store.records())
    refreshed = 0
    for person_id in due_for_refresh(graph, now, config.refresh_per_run):
        login = graph.people[person_id].login
        try:
            user = read(f"users/{login}")
            orgs = read(f"users/{login}/orgs")
        except (RuntimeError, ValueError, KeyError, OSError, httpx.HTTPError):
            continue
        if not isinstance(user, dict) or not isinstance(orgs, list):
            continue
        for record in affiliation_changes(
            graph, user, observed_affiliations(user, orgs), now
        ):
            store.append(AFFILIATION, record)
        refreshed += 1
    return {
        "assessed": len(due),
        "vouches": written - held - skeptical,
        "skeptical": skeptical,
        "holds": held,
        "affiliations_refreshed": refreshed,
    }


# ---------- for triage runs: one lookup function per run ----------

Standing = Callable[[str], dict]


def load_standing() -> Standing | None:
    """A `login -> standing` lookup over the graph as it is now, or None when
    the graph is off or unreachable. Triage runs never fail on the graph."""
    from prefect.variables import Variable

    from flows.github import CONFIG_VARIABLE
    from flows.runtime import secret_sync

    try:
        config = vouch_config(Variable.get(CONFIG_VARIABLE, default={}))
        if config.mode == "off":
            return None
        graph = Graph(SpaceStore(config, lambda: secret_sync(PASSWORD_BLOCK)).records())
    except Exception:  # noqa: BLE001 - the graph is advisory; triage goes on without it
        logging.getLogger(__name__).warning(
            "Contributor graph unavailable", exc_info=True
        )
        return None
    orgs = dict(config.orgs)
    return lambda login: graph.standing(login, orgs)
