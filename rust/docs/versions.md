# Component versions

Use `fastmcp::versions` to compare component versions and combine a caller's
requested version with a provider's supported range. These helpers operate
on version strings. They do not change what a server registers or lists.

## Match a version

`VersionSpec::default()` accepts every version. Add an inclusive lower bound
with `gte` or an exclusive upper bound with `lt`. An exact request takes
precedence over both bounds on the same spec. To apply both a request and
a separate constraint, intersect them.

```rust
use fastmcp::versions::VersionSpec;

let supported = VersionSpec::default().gte("1").lt("2");
let request = VersionSpec::exact("v1.0");
let allowed = supported.intersect(&request);

assert!(allowed.matches(Some("1")));
assert!(!allowed.matches(Some("1.1")));
assert!(!supported.matches(Some("2")));
```

Pass `None` for a component that has no version. As in Python FastMCP,
`matches(None)` is true even when the ranges have no versions in common.
Use `matches_versioned` for a rule that should skip unversioned components.

## Select the newest version

Unversioned components sort first, then PEP 440 versions, then arbitrary
labels in case-sensitive text order. A label such as `latest` sorts above
every numeric version. Numeric parts compare by value, so `1.10` follows
`1.9`. Leading lowercase `v` prefixes and trailing zero release numbers
do not affect equality for PEP 440 versions.

Use `compare_versions` for equality and range checks. Use
`version_sort_key` to pick one spelling reproducibly when versions compare
equal. It breaks ties with the original text.

```rust
use fastmcp::versions::{compare_versions, version_sort_key};

assert!(compare_versions(Some("1.0"), Some("1")).is_eq());
let available = [None, Some("1.0"), Some("1")];
let newest = available.into_iter().max_by_key(|v| version_sort_key(*v));
assert_eq!(newest, Some(Some("1.0")));
```
