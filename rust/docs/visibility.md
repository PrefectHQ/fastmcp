# Visibility

Use `disable` to hide tools, prompts, resources and templates on a server.
The same rules apply to existing components and ones you register later.
A disabled component disappears from lists and the manifest. A request for
it gets the same response as a request for an unknown component.

```rust
use fastmcp::{Context, FastMCP, protocol::JsonObject, tools::Tool, visibility::Match};

fn main() {
    let tool = Tool::new("rotate", |_: Context, _: JsonObject| async { "done" })
        .tags(["maintenance"]);
    let server = FastMCP::new("ops")
        .tool(tool)
        .disable(Match::default().tags(["maintenance"]));

    let handle = server.handle();
    assert!(handle.get_tool("rotate").is_none());

    handle.enable(Match::default().names(["rotate"]));
    assert!(handle.get_tool("rotate").is_some());
}
```

The last matching rule decides. `enable_only` replaces earlier rules with an
allowlist. Later calls to `enable` or `disable` still apply. Every client shares
the server rules. A [caller rule](sessions.md) can override them for one
user. Enabling a component keeps its [auth checks](auth-checks.md) in force.

## Select components

A selector must match every criterion you set. Within one criterion any
value suffices. `Match::default()` selects nothing and `Match::all()` selects
everything.

- `names` matches names, resource URIs and URI templates.
- `tags` matches a component with at least one of the tags.
- `components` limits a rule to a set of component kinds.
- `version` selects versioned components matching a [VersionSpec](versions.md).
  An unversioned component never matches a version selector.
- `keys` matches exact keys, including the final `@` on unversioned
  components. A key without `@` logs a warning and matches nothing.

```rust
use fastmcp::{FastMCP, visibility::{ComponentKind, Match}};

fn main() {
    let public_tools = Match::default()
        .components([ComponentKind::Tool])
        .tags(["public"]);
    let server = FastMCP::new("library").enable_only(public_tools);
    let key = ComponentKind::Resource.key("data://guide", None);
    assert_eq!(key, "resource:data://guide@");
    server.handle().enable(Match::default().keys([key]));
}
```

Select a version by its ordering or by its exact spelling. For example,
`VersionSpec::exact("1.0")` matches versions `1` and `1.0`, while the
key `tool:read@1.0` matches only the second spelling.

```rust
use fastmcp::{FastMCP, versions::VersionSpec, visibility::Match};

let legacy = Match::default().names(["read"]).version(VersionSpec::default().lt("2"));
let server = FastMCP::new("library").disable(legacy);
```

Disabled versions stay out of the advertised version list. Without an
explicit pin, the server chooses the newest remaining version. A task
keeps its original version, so disabling that version also hides its
result until you enable it again.

## Mounts, transforms and notifications

An allowlist names components as clients see them. For example, after
mounting a child under `lib`, use `lib_read` to enable its `read` tool at
the parent. The child still applies its own rules. A disabled local
component blocks a mounted component with the same key. Python can let
the mounted component answer in its place.

Version selection accounts for parent rules through nested mounts,
mount renames, `Namespace` and `ToolTransform`. A custom transform can
rename a tool, prompt, fixed resource or local template. Disabling the
newest version under the public name leaves an older visible version
available. With visibility rules active, a read of a versioned local
template can run the template list transforms on matching registrations
to find the public template for the requested URI.

Apply version rules at the source for custom renames of provider templates
and when a provider or mounted server returns only its chosen version.

An explicit disable on a source also applies to a transform that renames
it or changes its tags. A rule on just one new alias leaves other aliases
available. The synchronous `ServerHandle::get_tool` checks injected tools
first. Registry lookups use registered names. Use
`ServerHandle::served_tool` for the tool a client can call after
[transforms](transforms.md).

If you hold a resolved tool, the server checks its alias again when you
call it and its source again when forwarding. A different version requires a
fresh lookup. With visibility rules in effect, a change of name, key or
tags also requires a fresh lookup.

When a rule changes, the server compares each subscriber's lists before
and after the rule and announces the lists that changed. On a server
with transforms, the server also compares the lists with and without
each added or removed registration. This runs list middleware and
providers for each subscriber.

An [app-only tool](apps.md) remains callable. The search tools omit it
from their model-facing catalog. Use `disable` to prevent calls too.
