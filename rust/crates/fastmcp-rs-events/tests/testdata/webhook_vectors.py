"""Write webhook_vectors.json from Python FastMCP's fastmcp_events.

Run it with the directory that holds fastmcp_events' webhooks.py and
webhook_delivery.py:

    python webhook_vectors.py path/to/fastmcp_events/fastmcp_events > webhook_vectors.json

webhooks.py uses only the standard library, so it is loaded by path.
webhook_delivery.py imports the whole server, so only its _digest function
is taken from its source; the IDs below are built from _digest the way
webhook_delivery.py builds them.
"""

import ast
import hashlib
import importlib.util
import json
import pathlib
import sys

package = pathlib.Path(sys.argv[1])

spec = importlib.util.spec_from_file_location("webhooks", package / "webhooks.py")
webhooks = importlib.util.module_from_spec(spec)
spec.loader.exec_module(webhooks)

source = (package / "webhook_delivery.py").read_text()
digest_def = next(
    node
    for node in ast.parse(source).body
    if isinstance(node, ast.FunctionDef) and node.name == "_digest"
)
namespace = {"json": json, "hashlib": hashlib, "Any": object}
exec(compile(ast.Module([digest_def], []), "webhook_delivery.py", "exec"), namespace)
_digest = namespace["_digest"]

SECRET = "whsec_" + "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"  # 24 bytes
SECRET_64 = "whsec_" + "a" * 86 + "=="  # 64 bytes

signatures = []
for secret, message_id, timestamp, body in [
    (SECRET, "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265330, '{"test": 2432232314}'),
    (SECRET, "msg_verification_00", 1765400000, '{"type":"verification","challenge":"abc"}'),
    (SECRET_64, "msg_é", 0, '{"data":{"name":"café 😀"}}'),
    (SECRET, "msg_empty", 1765400000, ""),
]:
    signature = webhooks.sign(secret, message_id, timestamp, body.encode())
    headers = {
        "webhook-id": message_id,
        "webhook-timestamp": str(timestamp),
        "webhook-signature": signature,
    }
    # verify_webhook checks the age against now, so it is given a tolerance
    # wide enough to cover any timestamp here.
    if body:
        webhooks.verify_webhook(secret, headers, body.encode(), tolerance=1 << 62)
    signatures.append(
        {
            "secret": secret,
            "id": message_id,
            "timestamp": timestamp,
            "body": body,
            "signature": signature,
        }
    )

principals = [
    ("client", None, None),
    ("client", "https://issuer.example", "user-1"),
    ("clïent", "https://issuer.example/ü", "用户😀"),
    ("a\"b\\c\n\t<>& \x7f\x01\b\f", None, "s"),
]
argument_sets = [
    {},
    {"repo": "api"},
    {"z": 1, "a": [1.0, 0.1, -0.0, 1e16, 1e15, 1e-4, 1e-5, 123456789012345678901234567890]},
    {"nested": {"b": None, "a": True, "c": False}, "é": "😀", "big": 2.5e-300},
]
ids = []
for client_id, issuer, subject in principals:
    principal = json.dumps([client_id, issuer, subject], separators=(",", ":"))
    for arguments in argument_sets:
        url = "https://hooks.example/é?x=1"
        name = "build.finished"
        ids.append(
            {
                "client_id": client_id,
                "issuer": issuer,
                "subject": subject,
                "url": url,
                "name": name,
                "arguments": json.dumps(arguments),
                "principal": principal,
                "subscription": "sub_" + _digest(principal, url, name, arguments)[:24],
                "client_index": "client-" + _digest(principal)[:32],
                "verified": "verified-" + _digest(principal, url)[:32],
            }
        )

messages = []
for sub_id, previous, timestamp, data in [
    ("sub_abc", "c-1", "2026-12-11T06:00:00.123456Z", {"repo": "api", "n": 1.5}),
    ("sub_abc", "c-1", None, {"é": ["😀", 2]}),
]:
    identity = _digest(previous, timestamp, data)
    messages.append(
        {
            "subscription": sub_id,
            "previous": previous,
            "timestamp": timestamp,
            "data": json.dumps(data),
            "identity": identity,
            "message": "msg_" + _digest(sub_id, identity)[:32],
        }
    )

controls = []
for kind, sub_id, at in [("gap", "sub_abc", "c-9"), ("terminated", "sub_abc", None)]:
    controls.append(
        {
            "kind": kind,
            "subscription": sub_id,
            "at": at,
            "id": f"msg_{kind}_" + _digest(sub_id, at or "")[:24],
        }
    )

hosts = [
    {"host": host, "key": "verifying-" + _digest(host)[:32]}
    for host in ["hooks.example", "café.example".encode("idna").decode("ascii")]
]

json.dump(
    {
        "signatures": signatures,
        "ids": ids,
        "messages": messages,
        "controls": controls,
        "hosts": hosts,
    },
    sys.stdout,
    indent=2,
    ensure_ascii=False,
)
sys.stdout.write("\n")
