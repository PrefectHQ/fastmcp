import httpx2
import pytest
from fastmcp_events.integrations import gmail

from fastmcp_events import poll_events_mcp
from tests.events.integrations.helpers import connect, make_server


class FakeGmail:
    def __init__(self):
        self.history_id = 100
        self.history = []
        self.messages = {}
        self.oldest = 0

    def add(self, mid, sender, subject, labels=("INBOX",)):
        self.history_id += 1
        message = {
            "id": mid,
            "threadId": "t" + mid,
            "labelIds": list(labels),
            "snippet": subject[:10],
            "internalDate": "1796580000000",
            "payload": {
                "headers": [
                    {"name": "From", "value": sender},
                    {"name": "Subject", "value": subject},
                ]
            },
        }
        self.messages[mid] = message
        self.history.append((self.history_id, message))

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        assert request.headers["authorization"] == "Bearer tok"
        path = request.url.path.removeprefix("/gmail/v1/users/me")
        if path == "/profile":
            return httpx2.Response(200, json={"historyId": str(self.history_id)})
        if path == "/history":
            start = int(request.url.params["startHistoryId"])
            if start < self.oldest:
                return httpx2.Response(404)
            label = request.url.params["labelId"]
            records = [
                {
                    "id": str(h),
                    "messagesAdded": [
                        {"message": {"id": m["id"], "threadId": m["threadId"]}}
                    ],
                }
                for h, m in self.history
                if h > start and label in m["labelIds"]
            ]
            body = {"historyId": str(self.history_id)}
            if records:
                body["history"] = records
            return httpx2.Response(200, json=body)
        if path.startswith("/messages/"):
            return httpx2.Response(200, json=self.messages[path.split("/")[-1]])
        return httpx2.Response(404)


@pytest.fixture
def fake():
    return FakeGmail()


@pytest.fixture
def mcp(fake):
    async def token():
        return "tok"

    return make_server(
        gmail.register, token=token, transport=httpx2.MockTransport(fake)
    )


async def test_new_mail_after_cursor(fake, mcp):
    async with connect(mcp) as c:
        first = await poll_events_mcp(c, "gmail.message", {})
        assert first.events == [] and first.cursor == "100"
        fake.add("a", "Bill <bill@x.org>", "embargo date")
        fake.add("b", "news@spam.com", "deals", labels=("CATEGORY_PROMOTIONS",))
        fake.add("c", "Jake <jake@x.org>", "lambda")
        got = await poll_events_mcp(c, "gmail.message", {}, cursor=first.cursor)
        assert [e.data["id"] for e in got.events] == ["a", "c"]
        assert got.cursor == "103"
        bill = await poll_events_mcp(
            c, "gmail.message", {"sender": "bill@"}, cursor=first.cursor
        )
        assert [e.data["subject"] for e in bill.events] == ["embargo date"]
        again = await poll_events_mcp(c, "gmail.message", {}, cursor=got.cursor)
        assert again.events == []


async def test_expired_history_restarts_from_now(fake, mcp):
    fake.add("a", "x", "y")
    fake.oldest = 101
    async with connect(mcp) as c:
        got = await poll_events_mcp(c, "gmail.message", {}, cursor="50")
        assert got.truncated and got.cursor == "101" and got.events == []


async def test_batch_limit_resumes(fake, mcp):
    for i in range(5):
        fake.add(f"m{i}", "x", f"s{i}")
    async with connect(mcp) as c:
        one = await poll_events_mcp(c, "gmail.message", {}, cursor="100", max_events=2)
        assert [e.data["id"] for e in one.events] == ["m0", "m1"] and one.has_more
        two = await poll_events_mcp(c, "gmail.message", {}, cursor=one.cursor)
        assert [e.data["id"] for e in two.events] == ["m2", "m3", "m4"]
