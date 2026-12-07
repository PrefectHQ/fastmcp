import json
import os
import time

import httpx2
import pytest
from fastmcp_events.integrations import dagster

from fastmcp_events import poll_events_mcp
from tests.events.integrations.helpers import connect, make_server


class FakeDagster:
    def __init__(self):
        self.runs = []
        self.mats = {}

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        body = json.loads(request.content)
        v = body["variables"]
        if "runsOrError" in body["query"]:
            after = v["filter"]["updatedAfter"]
            statuses = v["filter"].get("statuses")
            hits = [
                r
                for r in self.runs
                if r["updateTime"] > after and (not statuses or r["status"] in statuses)
            ]
            hits.sort(
                key=lambda r: r["startTime"], reverse=True
            )  # newest first, like Dagster
            return httpx2.Response(
                200,
                json={
                    "data": {
                        "runsOrError": {
                            "__typename": "Runs",
                            "results": hits[: v["limit"]],
                        }
                    }
                },
            )
        key = "/".join(v["key"]["path"])
        if key not in self.mats:
            return httpx2.Response(
                200,
                json={"data": {"assetOrError": {"__typename": "AssetNotFoundError"}}},
            )
        hits = [m for m in self.mats[key] if int(m["timestamp"]) > int(v["after"])]
        return httpx2.Response(
            200,
            json={
                "data": {
                    "assetOrError": {
                        "__typename": "Asset",
                        "assetMaterializations": hits,
                    }
                }
            },
        )

    def run(self, rid, job, status, updated):
        self.runs.append(
            {
                "runId": rid,
                "jobName": job,
                "status": status,
                "startTime": updated - 5,
                "endTime": updated,
                "updateTime": updated,
                "tags": [{"key": "dagster/failure_reason", "value": "STEP_FAILURE"}]
                if status == "FAILURE"
                else [],
            }
        )

    def materialize(self, key, rid, ms):
        self.mats.setdefault(key, []).append(
            {
                "runId": rid,
                "timestamp": str(ms),
                "partition": None,
                "metadataEntries": [{"label": "rows", "description": None}],
            }
        )


@pytest.fixture
def fake():
    return FakeDagster()


@pytest.fixture
def mcp(fake):
    return make_server(
        dagster.register,
        graphql_url="http://dagster/graphql",
        transport=httpx2.MockTransport(fake),
    )


async def test_runs_oldest_update_first(fake, mcp):
    fake.run("r1", "daily", "SUCCESS", 110.0)
    fake.run("r2", "broken", "FAILURE", 105.0)
    fake.run("r0", "old", "SUCCESS", 90.0)
    async with connect(mcp) as c:
        got = await poll_events_mcp(c, "dagster.run", {}, cursor="100")
        assert [(e.data["run_id"], e.data["status"]) for e in got.events] == [
            ("r2", "FAILURE"),
            ("r1", "SUCCESS"),
        ]
        assert got.cursor == "110.0"
        fails = await poll_events_mcp(
            c, "dagster.run", {"statuses": ["FAILURE"]}, cursor="100"
        )
        assert [e.data["failure_reason"] for e in fails.events] == ["STEP_FAILURE"]
        again = await poll_events_mcp(c, "dagster.run", {}, cursor=got.cursor)
        assert again.events == []


async def test_asset_materializations(fake, mcp):
    fake.materialize("warehouse/revenue", "r1", 2000)
    fake.materialize("warehouse/revenue", "r0", 500)
    async with connect(mcp) as c:
        got = await poll_events_mcp(
            c,
            "dagster.asset.materialized",
            {"assets": ["warehouse/revenue", "missing"]},
            cursor="1000",
        )
        assert [(e.data["asset"], e.data["run_id"]) for e in got.events] == [
            ("warehouse/revenue", "r1")
        ]
        assert got.cursor == "2000"


@pytest.mark.integration
@pytest.mark.skipif(
    not os.environ.get("DAGSTER_GRAPHQL_URL"), reason="set DAGSTER_GRAPHQL_URL"
)
async def test_live_dagster():
    mcp = make_server(dagster.register)
    async with connect(mcp) as c:
        got = await poll_events_mcp(
            c, "dagster.run", {}, cursor=str(time.time() - 86400)
        )
        assert all(e.data["run_id"] for e in got.events)
