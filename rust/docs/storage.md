---
title: Storage
description: Keep server state in a key-value store, in memory, in files, or in Redis, encrypted with Fernet, in the formats Python FastMCP writes.
---

A server keeps some state of its own between requests: the clients an OAuth
proxy has registered, the tokens it holds for them, and the codes it has
issued.  fastmcp-sdk keeps that state in a key-value store, as Python FastMCP
does with py-key-value.  `fastmcp::store::Store` has five operations.

- `get(collection, key)` returns the JSON object stored under a key in a
  collection, or `None` when there is none or it has expired.
- `put(collection, key, value, ttl)` stores a JSON object, replacing any
  value already there.  The value expires after `ttl`.
- `delete(collection, key)` removes the value and returns whether this call
  removed a value that had not expired.
- `put_if_absent(collection, key, value, ttl)` stores a JSON object only
  when no value that has not expired is under the key, and returns whether
  it stored it.
- `put_if_present(collection, key, value, ttl)` replaces a live value and
  resets its TTL. It returns `false` if the value expired or another
  request deleted it. A late write cannot bring an ended session back.

Custom stores must implement both conditional writes atomically.

There is no way to list the keys in a collection.

## Choose a store

| Store | Crate | Keeps entries | Shared by replicas |
| --- | --- | --- | --- |
| `MemoryStore` | `fastmcp-sdk` | in this process | no |
| `FileStore` | `fastmcp-sdk-store-file` | in files under one directory | when they share the directory |
| `RedisStore` | `fastmcp-sdk-store-redis` | in a Redis database | yes |
| `EncryptedStore` | `fastmcp-sdk-store-encrypted` | in the store it wraps, encrypted | as the wrapped store is |

The memory store is the default and what tests use.  The file and Redis
stores write the same files and Redis keys that Python FastMCP's stores
write, so either language reads what the other wrote.  Add a companion crate
from this repository the way you add `fastmcp-sdk`:

```toml
[dependencies]
fastmcp-sdk-store-redis = { git = "https://github.com/PrefectHQ/fastmcp" }
```

## Store and read values

A value is a `serde_json::Map`, so it is always a JSON object.  A time to
live is a `Ttl`: `Ttl::After(duration)`, or `Ttl::Never` for a value that
stays until it is deleted.

```rust
use std::time::Duration;

use fastmcp::store::{MemoryStore, Store, Ttl};
use serde_json::{Map, json};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let store = MemoryStore::new();
    let mut client = Map::new();
    client.insert("client_id".into(), json!("app"));
    client.insert("redirect_uris".into(), json!(["http://127.0.0.1:8080/callback"]));

    store.put("clients", "app", client.clone(), Ttl::Never).await?;
    assert_eq!(store.get("clients", "app").await?, Some(client));

    let mut code = Map::new();
    code.insert("client_id".into(), json!("app"));
    store.put("codes", "abc", code, Ttl::After(Duration::from_secs(300))).await?;
    Ok(())
}
```

A `Ttl::After` of zero is `StoreError::InvalidTtl`, as Python rejects a TTL
of zero.  A TTL computed from a deadline that has already passed therefore
fails instead of storing a value that expires at once.  So does a TTL that
ends after the year 9999, the last year Python can read.

## Consume a value exactly once

`delete` returns `true` to at most one caller, and only for a value that had
not expired, in every store.  That makes it the check for a single-use value
such as an authorization code: of several replicas that try to redeem the
same code at once, one gets `true`, and the code needs no separate read.

```rust
use std::time::Duration;

use fastmcp::store::{MemoryStore, Store, Ttl};
use serde_json::Map;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let store = MemoryStore::new();
    let ttl = Ttl::After(Duration::from_secs(300));
    store.put("codes", "abc", Map::new(), ttl).await?;

    assert!(store.delete("codes", "abc").await?, "the first redemption wins");
    assert!(!store.delete("codes", "abc").await?, "a second one is refused");
    Ok(())
}
```

Python's file store returns `true` for an expired entry that is still on
disk, and Python's Redis store for an expired entry Redis has not dropped
yet.  These stores return `false` for both.

## Claim a key exactly once

`put_if_absent` is the other half: it returns `true` to at most one of
several callers that put the same key at once, in every store, so a caller
that gets `true` has claimed the key.  The OAuth proxy records each identity
assertion's `jti` this way, so an assertion presented to several replicas at
once is accepted once.  An expired value counts as absent and is replaced.

```rust
use std::time::Duration;

use fastmcp::store::{MemoryStore, Store, Ttl};
use serde_json::Map;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let store = MemoryStore::new();
    let ttl = Ttl::After(Duration::from_secs(300));

    assert!(store.put_if_absent("jtis", "j1", Map::new(), ttl).await?, "the first use wins");
    assert!(!store.put_if_absent("jtis", "j1", Map::new(), ttl).await?, "a replay is refused");
    Ok(())
}
```

## Store values of one type

`Collection<T>` reads and writes values of one Rust type in one collection,
as Python's `PydanticAdapter` does.  A type whose JSON schema is an object,
such as a struct, a map, or a newtype over either, is stored as that object.  Any other type, such as
a `Vec` or a `String`, is stored as `{"items": value}`, so Python reads a
`list[Tool]` that Rust stored and Rust reads one that Python stored.

```rust
use fastmcp::store::{AnyStore, Collection, MemoryStore, Store, Ttl};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::json;

#[derive(Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
struct Client {
    client_id: String,
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let store = AnyStore::new(MemoryStore::new());

    let clients = Collection::<Client>::new(store.clone(), "clients");
    let client = Client { client_id: "app".into() };
    clients.put("app", &client, Ttl::Never).await?;
    assert_eq!(clients.get("app").await?, Some(client));

    let names = Collection::<Vec<String>>::new(store.clone(), "names");
    names.put("all", &vec!["a".to_owned(), "b".to_owned()], Ttl::Never).await?;
    let stored = store.get("names", "all").await?.unwrap_or_default();
    assert_eq!(stored["items"], json!(["a", "b"]));
    Ok(())
}
```

`AnyStore` holds any store behind one type that clones cheaply, so a
server can take whichever store the application chooses and share it.

## Keep entries in files

`FileStore` keeps each collection in a directory and each key in a JSON
file, in the layout of Python's file store, with names sanitized the same
way.  It creates the directory with permission 0700 and each file with 0600
on Unix.

```rust
use fastmcp::store::{Store, Ttl};
use fastmcp_store_file::FileStore;
use serde_json::Map;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let dir = tempfile::tempdir()?;
    let store = FileStore::new(dir.path())?;
    store.put("mcp-upstream-tokens", "a1b2c3", Map::new(), Ttl::Never).await?;
    assert!(dir.path().join("S_mcp_upstream_tokens-064b3cac/a1b2c3.json").exists());

    // Expired entries read as missing; cull removes their files.
    store.cull().await?;
    Ok(())
}
```

Several processes can share the directory.  A put writes a temporary file
and renames it over the old one, and a delete first renames the file to a
name of its own, so only one deleter gets it.  A `put_if_absent` writes a
temporary file and hard-links it to the key's name, which fails when a file
is there.  A root-wide filesystem lock spans inspection, removal of an
expired entry, and the link, so separate processes sharing the directory
cannot both create a live entry.  Puts, deletes and culls share this lock, so a
conditional update cannot race a delete. Use a local filesystem that
supports locking and atomic renames. Python writers do not take this
lock, so keep them off the tree during writes.
The lock lives in
`.fastmcp-put-if-absent.lock`; if it stays busy for 30 seconds, the call
returns an I/O timeout error.  Each operation runs to the end on tokio's
blocking thread pool, even when its caller stops waiting,
so a cancelled call leaves no temporary file.

The store opens its directory once and opens every collection and file
relative to it.  It refuses a path that a symbolic link, or a junction on
Windows, leads out of the directory, with an I/O error of kind
`PermissionDenied`, and cull skips such links.  Another process that can
write in the directory therefore cannot send the store outside it, even by
swapping a collection's directory for a link while an operation runs.

Names that are only ASCII letters, digits, and underscores are used as they
are, so on a file system that ignores case, the default on macOS and
Windows, two such keys that differ only in case share a file.  A name longer
than the limit that needs no character replaced is cut short with no hash,
so two long keys with the same beginning share a file too.  Keys a server
makes, such as random tokens and hashes, are safe.  Python's file store maps
these names the same way.

## Keep entries in Redis

`RedisStore` keeps each entry under the Redis key `<collection>::<key>`, as
the JSON document Python's Redis store writes, with the same expiry in
seconds.  Deletes use `GETDEL`, which needs Redis 6.2 or later.
`put_if_absent` runs a short Lua script with `EVAL` that sets the key only
when it is missing or still holds the expired value the store last read, so
Redis must allow scripts. `put_if_present` uses the same script to
replace only the live document the store read. If the key disappears
before the update, the script leaves it missing.

```rust no_run
use fastmcp::store::{Store, Ttl};
use fastmcp_store_redis::RedisStore;
use serde_json::Map;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let store = RedisStore::connect("redis://localhost:6379/0").await?;
    store.put("clients", "app", Map::new(), Ttl::Never).await?;
    Ok(())
}
```

`RedisStore::connect` opens a redis-rs `ConnectionManager`, which reconnects
after Redis drops the connection.  `RedisStore::new` takes any redis-rs
connection that clones, such as one you build for TLS, with one of
redis-rs's TLS features, or for a cluster.  A `ConnectionManager` fails a
command that gets no reply within 500 milliseconds, by default.  A delete
whose reply does not arrive is an error even if Redis removed the entry, so
a single-use code can be consumed with no caller seeing `true`, though
never by two.

## Encrypt values

`EncryptedStore` wraps any store and encrypts each value with Fernet before
it stores it, in the envelope Python's `FernetEncryptionWrapper` writes:

```json
{"__encrypted_data__": "<standard base64 of the Fernet token>", "__encryption_version__": 1}
```

`key_from_secret` and `key_from_passphrase` derive keys as Python FastMCP's
OAuth proxy does: HKDF-SHA256 for high-entropy material such as a client
secret, and PBKDF2-HMAC-SHA256 with 1,000,000 iterations for a passphrase.
The proxy derives its token signing key from the upstream client secret, and
its storage key from the signing key's text:

```rust
use fastmcp::store::{MemoryStore, Store, Ttl};
use fastmcp_store_encrypted::{EncryptedStore, key_from_secret};
use serde_json::{Map, json};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let signing_key = key_from_secret("upstream-client-secret", "fastmcp-jwt-signing-key");
    let storage_key = key_from_secret(&signing_key, "fastmcp-storage-encryption-key");
    let store = EncryptedStore::new(MemoryStore::new(), &storage_key)?.unreadable_as_missing();

    let mut token = Map::new();
    token.insert("access_token".into(), json!("secret"));
    store.put("mcp-upstream-tokens", "user", token.clone(), Ttl::Never).await?;
    assert_eq!(store.get("mcp-upstream-tokens", "user").await?, Some(token));
    Ok(())
}
```

`with_previous_key` adds a key that decrypts but never encrypts, so values
written before a key rotation stay readable.  `unreadable_as_missing` makes
a value that no key decrypts read as missing instead of as
`StoreError::Decrypt`; Python FastMCP's OAuth proxy configures its store
this way, so after a key change its clients register again instead of
failing.

A value stored without encryption, with no `__encrypted_data__` member, is
returned as it is, as Python does.  Anyone who can write to the inner store
can therefore plant a plain value, and can move an encrypted value from one
key to another, because the encryption does not bind a value to its key.
Keep the inner store as private as the keys.

## Share a store with Python

The file tree, the Redis keys, the entry documents, the encryption envelope,
and the key derivations match Python FastMCP 4.2.8 and py-key-value 0.4.6.
Golden files that Python writes, and tests in which Python reads what Rust
wrote, check every one of them.  A Rust server can therefore read a store a
Python server wrote, and the other way around.

Running a Rust server and a Python server against one store at the same
time is not something fastmcp-sdk promises: the records a component keeps,
such as the OAuth proxy's, follow Python's field names, but Python can
change them in any release.

## Test code that uses a store

`ManualClock` is a clock that moves only when a test moves it.  Give it to a
store with `with_clock` to expire entries without waiting:

```rust
use std::time::{Duration, SystemTime};

use fastmcp::store::{ManualClock, MemoryStore, Store, Ttl};
use serde_json::Map;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let clock = ManualClock::new(SystemTime::now());
    let store = MemoryStore::new().with_clock(clock.clone());
    store.put("codes", "abc", Map::new(), Ttl::After(Duration::from_secs(300))).await?;

    clock.advance(Duration::from_secs(300));
    assert_eq!(store.get("codes", "abc").await?, None);
    Ok(())
}
```

The file and Redis stores take a clock the same way.  Redis still expires
keys by its own clock, which a `ManualClock` does not move.

To check a store of your own, turn on fastmcp-sdk's `testing` feature in your
dev-dependencies and run `fastmcp::store::testing::check_store` on a
multi-threaded runtime.  It runs every check that the stores in this
repository pass, including 50 concurrent deletes of one key and 50
concurrent `put_if_absent` calls, and opens a
store for each check with a `ManualClock`:

```rust
use fastmcp::store::{MemoryStore, testing::check_store};

#[tokio::main]
async fn main() {
    check_store(|clock| MemoryStore::new().with_clock(clock)).await;
}
```
