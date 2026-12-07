import os
from contextlib import asynccontextmanager
from datetime import UTC, datetime, timedelta

import pytest
from fastmcp_events.integrations import prefect
from prefect.client.schemas.events import EventPage
from prefect.events.filters import EventFilter, EventOrder
from prefect.events.schemas.events import ReceivedEvent

from fastmcp_events import poll_events_mcp
from tests.events.integrations.helpers import connect, make_server

T0 = datetime(2026, 12, 6, 12, tzinfo=UTC)


def received(
    i: int, name: str, state: str | None = None, deployment: str | None = None
):
    resource = {
        "prefect.resource.id": f"prefect.flow-run.run{i}",
        "prefect.resource.name": f"run-{i}",
    }
    if state:
        resource |= {"prefect.state-type": state, "prefect.state-name": state.title()}
    related = [
        {"prefect.resource.id": "prefect.flow.f", "prefect.resource.role": "flow",
         "prefect.resource.name": "etl"},
    ]  # fmt: skip
    if deployment:
        related.append(
            {"prefect.resource.id": "prefect.deployment.d", "prefect.resource.role": "deployment",
             "prefect.resource.name": deployment}
        )  # fmt: skip
    return ReceivedEvent(
        occurred=T0 + timedelta(seconds=i),
        received=T0 + timedelta(seconds=i),
        event=name,
        resource=resource,
        related=related,
        id=f"00000000-0000-0000-0000-00000000000{i}",
    )


class FakePrefectClient:
    """Answers read_events with Prefect's own filter logic, two events per page."""

    def __init__(self, events: list[ReceivedEvent]):
        self.events = events
        self.filters: list[EventFilter] = []

    async def read_events(self, filter: EventFilter, limit: int) -> EventPage:
        self.filters.append(filter)
        hits = [e for e in self.events if filter.includes(e)]
        hits.sort(key=lambda e: e.occurred, reverse=filter.order == EventOrder.DESC)
        self.pending = hits
        return self.page(0)

    async def read_events_page(self, next_page: str) -> EventPage:
        return self.page(int(next_page.rsplit("=", 1)[1]))

    def page(self, offset: int) -> EventPage:
        nxt = offset + 2
        more = nxt < len(self.pending)
        return EventPage(
            events=self.pending[offset:nxt],
            total=len(self.pending),
            next_page=f"http://prefect/api/events/filter/next?offset={nxt}"
            if more
            else None,
        )


@pytest.fixture
def fake():
    return FakePrefectClient([
        received(1, "prefect.flow-run.Running", "RUNNING"),
        received(2, "prefect.flow-run.Failed", "FAILED", "nightly"),
        received(3, "prefect.deployment.updated"),
        received(4, "prefect.flow-run.Completed", "COMPLETED", "hourly"),
        received(5, "prefect.flow-run.Failed", "FAILED", "hourly"),
    ])  # fmt: skip


@pytest.fixture
def mcp(fake):
    @asynccontextmanager
    async def client():
        yield fake

    return make_server(prefect.register, client=client)


def ids(batch):
    return [e.event_id[-1] for e in batch.events]


async def test_reads_across_pages_in_order(fake, mcp):
    async with connect(mcp) as c:
        got = await poll_events_mcp(c, "prefect.event", {}, cursor=T0.isoformat())
        assert ids(got) == ["1", "2", "3", "4", "5"]
        assert not got.has_more
        assert fake.filters[0].order == EventOrder.ASC


async def test_limit_stops_and_resumes(mcp):
    async with connect(mcp) as c:
        one = await poll_events_mcp(
            c, "prefect.event", {}, cursor=T0.isoformat(), max_events=3
        )
        assert ids(one) == ["1", "2", "3"] and one.has_more
        two = await poll_events_mcp(c, "prefect.event", {}, cursor=one.cursor)
        # the late-arrival window reads 1-3 again; clients drop them by id
        assert {"4", "5"} <= set(ids(two))


async def test_event_prefix_filter(fake, mcp):
    async with connect(mcp) as c:
        got = await poll_events_mcp(
            c,
            "prefect.event",
            {"event": ["prefect.deployment."]},
            cursor=T0.isoformat(),
        )
        assert ids(got) == ["3"]
        assert fake.filters[0].event.prefix == ["prefect.deployment."]


async def test_flow_run_states_filtered(fake, mcp):
    async with connect(mcp) as c:
        got = await poll_events_mcp(
            c,
            "prefect.flow-run.state",
            {"states": ["failed"], "deployment": "hourly"},
            cursor=T0.isoformat(),
        )
        assert [
            (e.data["flow_run_id"], e.data["state"], e.data["flow"]) for e in got.events
        ] == [("run5", "FAILED", "etl")]
        assert fake.filters[0].event.name == ["prefect.flow-run.Failed"]


async def test_no_cursor_starts_from_now(mcp):
    async with connect(mcp) as c:
        got = await poll_events_mcp(c, "prefect.event", {})
        assert got.events == [] and got.cursor


@pytest.mark.integration
@pytest.mark.skipif(not os.environ.get("PREFECT_API_URL"), reason="set PREFECT_API_URL")
async def test_live_prefect():
    mcp = make_server(prefect.register)
    async with connect(mcp) as c:
        since = (datetime.now(UTC) - timedelta(days=3)).isoformat()
        got = await poll_events_mcp(c, "prefect.event", {}, cursor=since, max_events=5)
        assert 0 < len(got.events) <= 5
        states = await poll_events_mcp(
            c, "prefect.flow-run.state", {}, cursor=since, max_events=5
        )
        assert all(e.data["state"] for e in states.events)
