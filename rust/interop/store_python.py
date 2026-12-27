# /// script
# requires-python = ">=3.10"
# dependencies = [
#     "fastmcp==4.2.8",
#     "py-key-value-aio[filetree,memory,redis]==0.4.6",
#     "cryptography==50.0.0",
#     "joserfc==1.7.7",
#     "redis==8.0.1",
# ]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP's side of the shared-store contract.

The versions above are the ones FastMCP 4.2.8's lock file pins.

    store_python.py golden <dir>
        Writes the golden files the Rust store tests read, under <dir> laid
        out as the repository is, in the tests/testdata directory of the
        fastmcp-sdk, fastmcp-sdk-store-file, fastmcp-sdk-store-encrypted, and
        fastmcp-sdk-store-redis crates. Every file comes from Python
        FastMCP's and py-key-value's own code, with the clock and Fernet's
        random IV fixed so that a second run writes the same bytes.
        crates/fastmcp-sdk-store-file/tests/interop_python.rs runs this and
        fails when the output differs from the committed files.

    store_python.py read <spec.json>
        Reads the entries the spec lists from a file tree or a Redis
        database that the Rust stores wrote, through py-key-value's stores
        and FastMCP's FernetEncryptionWrapper, and prints their values as a
        JSON list, with null for an entry Python cannot read. The spec is

            {"tree": "<dir>" | null, "redis_url": "<url>" | null,
             "fernet_key": "<key>" | null,
             "entries": [["<collection>", "<key>"], ...]}

    store_python.py ex <spec.json>
        Puts an empty entry for each key the spec lists in a Redis database
        through py-key-value's RedisStore, with the real clock and the TTL
        in seconds the spec gives, reads the Redis TTL right after each put,
        and prints the TTLs as a JSON object by key. The spec is

            {"redis_url": "<url>", "collection": "<collection>",
             "ttls": {"<key>": <seconds>, ...}}

Regenerate the golden files from the repository root with

    uv run --script interop/store_python.py golden .
"""

import asyncio
import base64
import hashlib
import json
import shutil
import sys
import tempfile
import warnings
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any

import key_value.aio._utils.time_to_live as time_to_live
import key_value.aio.stores.filetree.store as filetree_module
from cryptography.fernet import Fernet
from key_value.aio._utils.sanitization import HashFragmentMode, HybridSanitizationStrategy
from key_value.aio.adapters.pydantic import PydanticAdapter
from key_value.aio.stores.filetree import (
    FileTreeStore,
    FileTreeV1CollectionSanitizationStrategy,
    FileTreeV1KeySanitizationStrategy,
)
from key_value.aio.stores.filetree.store import FILE_NAME_ALLOWED_CHARACTERS
from key_value.aio.stores.memory import MemoryStore
from key_value.aio.stores.redis import RedisStore
from key_value.aio.wrappers.encryption import FernetEncryptionWrapper

from pydantic import BaseModel
from redis.asyncio import Redis

import fastmcp.server.auth.jwt_issuer as jwt_issuer
from fastmcp.server.auth.jwt_issuer import JWTIssuer, derive_jwt_key

# The clock every golden entry is written at, and the one expired entry's.
NOW = datetime(2026, 12, 10, 12, 0, 0, tzinfo=timezone.utc)
LONG_AGO = datetime(2026, 1, 1, 0, 0, 0, tzinfo=timezone.utc)
CENTURY = 100 * 365 * 24 * 3600

# Fernet's timestamp and IV, fixed so the tokens are the same on every run.
FERNET_TIME = int(NOW.timestamp())
FERNET_IV = bytes(range(16))

# The key derivations OAuthProxy runs (oauth_proxy/proxy.py): the signing
# key from the upstream client secret, and the storage key from the
# signing key's base64url text.
CLIENT_SECRET = "upstream-client-secret-value"
PASSPHRASE = "my-signing-passphrase"
SIGNING_KEY = derive_jwt_key(high_entropy_material=CLIENT_SECRET, salt="fastmcp-jwt-signing-key")
STORAGE_KEY = derive_jwt_key(high_entropy_material=SIGNING_KEY.decode(), salt="fastmcp-storage-encryption-key")
# A key the store used before a rotation, for the entry only it decrypts.
OLD_KEY = base64.urlsafe_b64encode(bytes(range(32, 64)))

clock = [NOW]

# FakeRedis stands in for redis.asyncio.Redis, which beartype warns about.
warnings.filterwarnings("ignore", message=r".*violates type hint <class 'redis\.asyncio\.client\.Redis'>")


def fixed_now() -> datetime:
    return clock[0]


def fixed_now_plus(seconds: float) -> datetime:
    return clock[0] + timedelta(seconds=seconds)


def fixed_encrypt(self: Fernet, data: bytes) -> bytes:
    return self._encrypt_from_parts(data, FERNET_TIME, FERNET_IV)


time_to_live.now = fixed_now
time_to_live.now_plus = fixed_now_plus
filetree_module.now = fixed_now
Fernet.encrypt = fixed_encrypt

# The entries each golden store holds: (collection, key, value, ttl, clock).
ENTRIES = [
    (
        "mcp-oauth-proxy-clients",
        "https://claude.ai/oauth/claude-code-client-metadata",
        {"client_id": "https://claude.ai/oauth/claude-code-client-metadata", "redirect_uris": ["http://127.0.0.1:33418/callback"], "scope": "read write"},
        None,
        NOW,
    ),
    ("mcp-upstream-tokens", "a1b2c3", {"access_token": "at-ключ", "expires_in": 3600, "nested": {"list": [1, 2.5, None, True]}}, CENTURY, NOW),
    ("plain_collection", "plain_key", {"n": 1}, None, NOW),
    ("mcp-oauth-proxy-clients", "expired", {"gone": True}, 60, LONG_AGO),
]


class FakeRedis:
    """The calls RedisStore makes on a redis.asyncio.Redis, recorded."""

    def __init__(self) -> None:
        self.data: dict[str, dict] = {}

    async def get(self, name: str):
        entry = self.data.get(name)
        return entry["value"] if entry else None

    async def set(self, name: str, value: str) -> None:
        self.data[name] = {"value": value, "ex": None}

    async def setex(self, name: str, time: int, value: str) -> None:
        self.data[name] = {"value": value, "ex": time}


def file_tree(directory: Path) -> FileTreeStore:
    # As OAuthProxy builds its default store, which creates the directory
    # first because the strategies read its limits with os.pathconf.
    directory.mkdir(parents=True, exist_ok=True)
    return FileTreeStore(
        data_directory=directory,
        key_sanitization_strategy=FileTreeV1KeySanitizationStrategy(directory),
        collection_sanitization_strategy=FileTreeV1CollectionSanitizationStrategy(directory),
    )


def encrypted(store, key: bytes = STORAGE_KEY) -> FernetEncryptionWrapper:
    # As OAuthProxy wraps its default store.
    return FernetEncryptionWrapper(key_value=store, fernet=Fernet(key=key), raise_on_decryption_error=False)


async def put_entries(store) -> None:
    for collection, key, value, ttl, at in ENTRIES:
        clock[0] = at
        await store.put(key=key, value=value, collection=collection, ttl=ttl)
    clock[0] = NOW


async def put_encryption_extras(plain_store, store_with_old_key) -> None:
    """An entry stored without encryption, and one under the old key."""
    await plain_store.put(key="unencrypted", value={"plain": True}, collection="mcp-upstream-tokens")
    await store_with_old_key.put(key="old-key", value={"rotated": True}, collection="mcp-upstream-tokens")


def remove_info_files(directory: Path) -> None:
    # Python writes a <collection>-info.json file holding the absolute path
    # of the collection's directory, which differs on every machine. Rust
    # does not read them, and Python writes its own when it finds none.
    for info in directory.glob("*-info.json"):
        info.unlink()


def write_json(path: Path, data) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2, sort_keys=True, ensure_ascii=False) + "\n", encoding="utf-8")


async def golden_file(out: Path) -> None:
    tree = out / "crates/fastmcp-sdk-store-file/tests/testdata/python-tree"
    shutil.rmtree(tree, ignore_errors=True)
    await put_entries(file_tree(tree))
    remove_info_files(tree)

    names = [
        "plain", "with space", "mcp-oauth-proxy-clients",
        "https://claude.ai/oauth/claude-code-client-metadata", "!", "_", "",
        "a!!!b", "ключ", "S_already", "x" * 300, "x-" * 150, "日本語キー", "🔑key",
    ]
    lengths = [250, 245, 40, 16]
    sanitized = {
        str(length): {
            name: HybridSanitizationStrategy(
                max_length=length,
                allowed_characters=FILE_NAME_ALLOWED_CHARACTERS,
                replacement_character="_",
                hash_fragment_mode=HashFragmentMode.ONLY_IF_CHANGED,
            ).sanitize(name)
            for name in names
        }
        for length in lengths
    }
    # The key length limit depends on the length of the store's directory.
    # Python reads the limits of a directory that exists, so this builds a
    # shallow one and one deep enough to leave less room than a file name.
    # Under /tmp with a fixed prefix, so its length, and so the output, is
    # the same on every Linux machine.
    shallow = Path(tempfile.mkdtemp(prefix="fastmcp-", dir="/tmp"))
    deep = shallow
    while len(deep.as_posix()) < 3950:
        deep = deep / ("d" * 200)
    deep.mkdir(parents=True)
    key_max = [
        {"directory_length": len(d.as_posix()), "max_length": FileTreeV1KeySanitizationStrategy(d).max_length}
        for d in (shallow, deep)
    ]
    shutil.rmtree(shallow)
    write_json(
        out / "crates/fastmcp-sdk-store-file/tests/testdata/python-names.json",
        {
            "sanitized": sanitized,
            "linux_key_max_length": key_max,
            "collection_max_length": FileTreeV1CollectionSanitizationStrategy(Path("/")).max_length,
        },
    )


class Client(BaseModel):
    client_id: str
    redirect_uris: list[str]


# What PydanticAdapter stores for values of each type: (name, type, value).
# A type whose JSON schema is not an object is wrapped as {"items": value}.
ADAPTED = [
    ("tools", list[dict[str, Any]], [{"name": "add", "description": "Adds."}, {"name": "sub"}]),
    ("names", list[str], ["a", "b"]),
    ("text", str, "hello"),
    ("count", int, 3),
    ("when", datetime, NOW),
    ("scores", dict[str, int], {"a": 1}),
    ("client", Client, Client(client_id="app", redirect_uris=["http://127.0.0.1:8080/callback"])),
]


async def golden_collection(out: Path) -> None:
    memory = MemoryStore()
    stored = {}
    for name, model, value in ADAPTED:
        await PydanticAdapter(key_value=memory, pydantic_model=model).put(key=name, value=value, collection="c")
        stored[name] = await memory.get(key=name, collection="c")
    write_json(out / "crates/fastmcp-sdk/tests/testdata/python-collection.json", stored)


async def golden_encrypted(out: Path) -> None:
    tree = out / "crates/fastmcp-sdk-store-encrypted/tests/testdata/python-tree"
    shutil.rmtree(tree, ignore_errors=True)
    plain = file_tree(tree)
    await put_entries(encrypted(plain))
    await put_encryption_extras(plain, encrypted(plain, OLD_KEY))
    remove_info_files(tree)

    issuer = JWTIssuer(issuer="http://localhost:8000", audience="http://localhost:8000/mcp", signing_key=SIGNING_KEY)
    real_time = jwt_issuer.time.time
    jwt_issuer.time.time = lambda: float(FERNET_TIME)
    try:
        token = issuer.issue_access_token(client_id="abc", scopes=["read"], jti="jti-1", expires_in=CENTURY)
    finally:
        jwt_issuer.time.time = real_time

    write_json(
        out / "crates/fastmcp-sdk-store-encrypted/tests/testdata/python-keys.json",
        {
            "client_secret": CLIENT_SECRET,
            "signing_key_from_secret": SIGNING_KEY.decode(),
            "passphrase": PASSPHRASE,
            "signing_key_from_passphrase": derive_jwt_key(low_entropy_material=PASSPHRASE, salt="fastmcp-jwt-signing-key").decode(),
            "storage_key": STORAGE_KEY.decode(),
            "storage_directory": hashlib.sha256(STORAGE_KEY).hexdigest()[:12],
            "old_key": OLD_KEY.decode(),
            "hs256_token": token,
        },
    )


async def golden_redis(out: Path) -> None:
    plain, secret = FakeRedis(), FakeRedis()
    await put_entries(RedisStore(client=plain))
    await put_entries(encrypted(RedisStore(client=secret)))
    await put_encryption_extras(RedisStore(client=secret), encrypted(RedisStore(client=secret), OLD_KEY))
    write_json(
        out / "crates/fastmcp-sdk-store-redis/tests/testdata/python-redis.json",
        {"storage_key": STORAGE_KEY.decode(), "plain": plain.data, "encrypted": secret.data},
    )


async def golden(out: Path) -> None:
    await golden_collection(out)
    await golden_file(out)
    await golden_encrypted(out)
    await golden_redis(out)


async def read(spec_path: Path) -> None:
    spec = json.loads(spec_path.read_text(encoding="utf-8"))
    if spec.get("tree"):
        store = file_tree(Path(spec["tree"]))
    else:
        store = RedisStore(url=spec["redis_url"])
    if spec.get("fernet_key"):
        store = encrypted(store, spec["fernet_key"].encode())
    values = [await store.get(key=key, collection=collection) for collection, key in spec["entries"]]
    print(json.dumps(values))


async def ex(spec_path: Path) -> None:
    spec = json.loads(spec_path.read_text(encoding="utf-8"))
    client = Redis.from_url(spec["redis_url"])
    store = RedisStore(client=client)
    collection = spec["collection"]
    ttls = {}
    for key, seconds in spec["ttls"].items():
        await store.put(key=key, value={}, collection=collection, ttl=seconds)
        ttls[key] = await client.ttl(f"{collection}::{key}")
    await client.aclose()
    print(json.dumps(ttls))


def real_now() -> datetime:
    return datetime.now(tz=timezone.utc)


def real_now_plus(seconds: float) -> datetime:
    return real_now() + timedelta(seconds=seconds)


def main() -> None:
    command, arg = sys.argv[1], Path(sys.argv[2])
    if command == "golden":
        asyncio.run(golden(arg))
    elif command == "read":
        # Read at the real time, so expiry is checked as a server would.
        time_to_live.now = real_now
        filetree_module.now = real_now
        asyncio.run(read(arg))
    elif command == "ex":
        time_to_live.now = real_now
        time_to_live.now_plus = real_now_plus
        asyncio.run(ex(arg))
    else:
        sys.exit(f"unknown command {command!r}")


if __name__ == "__main__":
    main()
