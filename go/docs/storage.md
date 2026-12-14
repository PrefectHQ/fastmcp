---
title: Storage
description: Keep server-side state, such as OAuth registrations and tokens, in memory, in files, or in Redis, encrypted with Fernet, in the formats Python FastMCP uses.
---

Some server features keep state between requests: an OAuth proxy keeps
client registrations, authorization codes, and upstream tokens, and
[sessions](sessions.md) keep each caller's session state and visibility
rules, in the store `fastmcp.WithSessionStore` gives. They keep it
in a `store.Store`, a key-value store of JSON objects grouped into
collections, with an optional time to live. It is the Go form of the
[py-key-value](https://github.com/strawgate/py-key-value) interface that
Python FastMCP uses.

| Package | Store | Use it for |
| --- | --- | --- |
| `store` | `store.NewMemory()` | Tests, development, and a single process. The default. |
| `store/file` | `file.New(dir)` | One server that keeps its state across restarts. |
| `store/redis` | `redis.New(client)` | Several replicas that share state. A separate module. |
| `store/encrypted` | `encrypted.New(inner, key)` | Wrapping any of them, so tokens are encrypted at rest. |

## The interface

A store has five methods. `Get` reports false when a key is missing or its
value has expired. `Put` takes a JSON object and a time to live, which must
be positive. `store.NoExpiry` keeps the value until it is deleted; it is
the Go form of Python's `ttl=None`. A time to live of zero or less returns
`store.ErrInvalidTTL`, as Python raises for one, so a time to live computed
from a deadline that has passed fails instead of storing the value forever:

```go
ctx := context.Background()
var s store.Store = store.NewMemory()

_ = s.Put(ctx, "codes", "abc", json.RawMessage(`{"client_id": "app"}`), 5*time.Minute)
value, ok, _ := s.Get(ctx, "codes", "abc")
fmt.Println(string(value), ok)
```

`Delete` reports whether this call removed a value that had not expired. In
every store, when several callers delete one key at once, at most one
deleter wins, and only for a live entry, so a caller that sees true owns
the value without reading it first. This is how a single-use authorization
code stays single-use across replicas, and stops working when it expires:

```go
first, _ := s.Delete(ctx, "codes", "abc")
second, _ := s.Delete(ctx, "codes", "abc")
fmt.Println(first, second)
```

`PutIfAbsent` stores a value only when no live value is under the key,
and reports whether it stored it. Of several callers at once, in every
store, at most one sees true, so a caller that sees true has claimed the
key. The OAuth proxy records each identity assertion's `jti` this way, so
an assertion presented to several replicas at once is accepted once.

`PutIfPresent` replaces a live value and starts its new time to live.
It returns false for a missing or expired key. A session update uses it
so that an in-flight change cannot recreate a session that ended.
Custom stores must make both conditional writes atomic across all writers.
Python's stores do not provide these operations.

There is no way to list keys; Python FastMCP never needs one, and it is slow
or unsafe in most backends.

`store.Collection` reads and writes one collection as a Go type, encoded as
JSON, in the layout Python's `PydanticAdapter` uses:

```go
ctx := context.Background()
clients := store.NewCollection[Client](store.NewMemory(), "mcp-oauth-proxy-clients")

_ = clients.Put(ctx, "app", Client{ID: "app", RedirectURIs: []string{"http://127.0.0.1:8080/callback"}}, store.NoExpiry)
c, ok, _ := clients.Get(ctx, "app")
fmt.Println(c.RedirectURIs[0], ok)
```

A struct or a map is stored as the object it encodes to. Any other type,
such as a slice, a string, or a `time.Time`, is stored as
`{"items": value}`, as `PydanticAdapter` stores a type whose JSON schema is
not an object, such as the `list[Tool]` that Python's caching middleware
keeps:

```go
tools := store.NewCollection[[]string](s, "tools")

_ = tools.Put(ctx, "names", []string{"add", "subtract"}, time.Hour)
raw, _, _ := s.Get(ctx, "tools", "names")
fmt.Println(string(raw))
```

## Files

`file.New` keeps each collection in a directory and each key in a JSON file,
in the layout of Python's `FileTreeStore` with its V1 sanitization
strategies. A name of letters, digits, and underscores is used as it is;
any other name gets an `S_` prefix and a hash, so URLs and paths are safe as
keys:

```go
dir, _ := os.MkdirTemp("", "fastmcp-store")
s, err := file.New(dir)
if err != nil {
	log.Fatal(err)
}
defer func() { _ = s.Close(); _ = os.RemoveAll(dir) }()
```

The store creates the directory with permission 0700, and every file
operation goes through an `os.Root`, so no key and no symbolic link reaches
outside it. A write goes to a temporary file that is renamed into place, so
a reader never sees half of a value. A delete first renames the file to a
name of its own, so only one deleter gets it, and then reads it to check
that the entry had not expired.

Go writers coordinate across processes using one `.fastmcp-put-if-absent.lock` file
in the root, outside the collection directories. Leave that file in
place. Writers wait up to ten seconds for the lock, or less if the
context ends sooner. Use a local filesystem with atomic rename and
reliable file locks (`flock` on Linux, macOS, the BSDs and Solaris,
or `LockFileEx` on Windows). On other platforms writes return an error
wrapping `errors.ErrUnsupported`. Python does not take this lock, so
never write to the same tree concurrently from Python and Go.

Python's file store differs here: its delete reports true for any file it
unlinks, including an expired entry whose file is still there. This store
reports false for that entry, as the memory and Redis stores do, so that
`Delete` means the same thing in every store.

An expired value reads as missing, but its file stays until something
deletes it. Run `Cull` on a schedule to remove the files of expired values:

```go
go func() {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if err := s.Cull(ctx); err != nil {
			log.Print(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}()
```

A collection name must not be empty or start with `S_` or `H_`, which
Python reserves for names it has sanitized.

The sanitization maps some different keys to one file, as it does in
Python. A key longer than the length limit that needs no character
replaced is cut short with no hash, so two such keys that differ only past
the limit share a file. The limit is 250 characters on Linux unless the
store's directory path is very long. A key that already starts with `S_`
can also match the sanitized form of another key. On a filesystem that ignores case, as macOS
and Windows do by default, keys of letters, digits, and underscores that
differ only in case share a file. The OAuth proxy's keys are random tokens,
UUIDs, and hashes, which none of this affects; use keys of that kind with
this store.

## Redis

The Redis store is the module `github.com/prefectlabs/fastmcp-go/store/redis`,
so programs that do not use it do not require a Redis client:

```sh
go get github.com/prefectlabs/fastmcp-go/store/redis
```

It takes a [go-redis](https://github.com/redis/go-redis) client, which you
configure and close:

```go
opts, err := goredis.ParseURL("redis://localhost:6379/0")
if err != nil {
	log.Fatal(err)
}
client := goredis.NewClient(opts)
defer func() { _ = client.Close() }()

s := redis.New(client)
```

Each value is the Redis key `<collection>::<key>`, so replicas that share a
database share the store. `Delete` is one `GETDEL`, which needs Redis 6.2
or later: of several replicas that redeem one code, at most one gets the
value back, and it checks the value's expiry time before it reports true.
`PutIfAbsent` and `PutIfPresent` read the key under `WATCH` and set it in
`MULTI`, so a write by another replica in between makes them read again.

A value with a time to live is set with `SET ... EX` and the seconds Python
sets: the whole seconds left when the entry is written, at least one. A
value set for a minute therefore usually gets `EX 59`. `Get` and `Delete`
also check the expiry time in the value, so a value set for less than a
second, which Redis keeps for one, still expires on time. A Redis value
that is not an entry document reads as missing, as it does in Python.

## Encryption

`encrypted.New` wraps any store so that it encrypts each value with
[Fernet](https://github.com/fernet/spec) before storing it. Python FastMCP's
OAuth proxy derives its storage key from the upstream client secret in two
steps, and `encrypted.KeyFromSecret` runs the same derivation:

```go
signing, _ := encrypted.KeyFromSecret("upstream-client-secret", "fastmcp-jwt-signing-key")
key, _ := encrypted.KeyFromSecret(signing, "fastmcp-storage-encryption-key")
inner := store.NewMemory()
s, err := encrypted.New(inner, key, encrypted.WithUnreadableAsMissing())
if err != nil {
	log.Fatal(err)
}
```

`KeyFromPassphrase` derives a key from a passphrase a person chose, with
PBKDF2 at 1,000,000 iterations, as Python does for a signing key given as a
string. A key from Python's `Fernet.generate_key()` works as it is.

By default, `Get` returns `encrypted.ErrDecrypt` for a value it cannot
decrypt. `WithUnreadableAsMissing` makes it report the value as missing
instead, as the OAuth proxy configures its store, so after a key change
clients register again instead of failing. To rotate a key without losing
values, encrypt with the new key and keep the old one for reading:

```go
newKey, _ := encrypted.KeyFromSecret("a new secret", "fastmcp-jwt-signing-key")
rotated, _ := encrypted.New(inner, newKey, encrypted.WithPreviousKeys(key))
value, _, _ := rotated.Get(ctx, "c", "k")
fmt.Println(string(value))
```

## Sharing a store with Python FastMCP

The file and Redis stores, the encryption envelope, and the key derivations
match Python FastMCP 4.2.8 and py-key-value 0.4.6 byte for byte where it
matters:

- each entry is the document py-key-value writes, `{"created_at": ...,
  "expires_at": ..., "value": {...}, "version": 1}`, with the collection
  and key added in Redis, and times in ISO 8601;
- Redis keys are `<collection>::<key>`, set with `SET ... EX` and the
  seconds Python computes;
- `store.Collection` wraps a value that is not an object as
  `{"items": value}`, as `PydanticAdapter` does;
- file and directory names follow the V1 sanitization strategies;
- an encrypted value is `{"__encrypted_data__": "<base64 of the Fernet
  token>", "__encryption_version__": 1}`;
- `KeyFromSecret` and `KeyFromPassphrase` are FastMCP's `derive_jwt_key`.

Golden files that Python writes with its own code, and tests in which
Python reads what Go wrote, check each of these, so either side can read
what the other wrote. Running a Python server and a Go server on one store
at the same time is not a supported setup: the records the OAuth proxy keeps follow
Python's field names, but nothing keeps the two in step as either changes.

## Writing a store

Any type with the five methods is a store. The `store/storetest` package
checks its behavior, including concurrent deletes and conditional writes.
Call `Run` from a test function, with a function that returns a new store:

```go
storetest.Run(t, func(*testing.T) store.Store { return store.NewMemory() })
```

Pass your own constructor in place of `store.NewMemory`. The expiry checks
each run in a `testing/synctest` bubble, so they move the clock without
waiting, and `Run` calls your constructor inside the bubble. Your store
passes them if it decides expiry by `time.Now`, as every store in this
module does, rather than by a clock in the backend. If your store holds a
network client, create the client in the constructor rather than sharing
one: the runtime stops the test with a fatal error when something a client
made inside one bubble, such as a pooled timer, is used outside it.
