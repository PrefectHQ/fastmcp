"""Task isolation between tokens of one client that carry no subject."""

import pytest
from fastmcp_tasks.context import get_task_scope

from fastmcp.server.auth import AccessToken
from tests.tasks.task_helpers import auth_scope


def _scope(token: str, **identity: object) -> str | None:
    access_token = AccessToken.model_validate(
        {"token": token, "client_id": "shared", "scopes": [], **identity}
    )
    with auth_scope(access_token):
        return get_task_scope()


def test_subjectless_tokens_have_separate_scopes():
    assert _scope("one") == _scope("one")
    assert _scope("one") != _scope("two")
    assert _scope("one") != "shared"
    assert "one" not in str(_scope("one"))


@pytest.mark.parametrize("identity", [{"claims": {"sub": "user"}}, {"subject": "user"}])
def test_subject_keeps_one_scope_across_tokens(identity: dict[str, object]):
    assert _scope("one", **identity) == _scope("two", **identity)
