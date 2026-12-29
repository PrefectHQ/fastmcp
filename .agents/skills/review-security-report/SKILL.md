---
name: review-security-report
description: Review FastMCP vulnerability reports before accepting, rejecting, patching, scoring, or publishing them. Use for security advisories, bug-bounty submissions, OAuth or MCP vulnerability claims, and proposed security fixes.
---

# Review a FastMCP security report

A working proof of concept establishes behavior, not ownership or classification. Identify the
component that violates a promised security boundary before changing code or advisory state.

## Identify the affected package

One repository ships more than one package: the Python distributions on PyPI (`fastmcp`,
`fastmcp-slim`, `fastmcp-tasks`, `fastmcp-events`, `fastmcp-remote`), the TypeScript library on
npm (`@prefecthq/fastmcp-ts`, source in `ts/`), the Go modules (`github.com/PrefectHQ/fastmcp/go`,
source in `go/`), the Rust crates (source in `rust/`) and the Zig package (source in `zig/`). Before anything else, establish which package and
ecosystem the reported code ships in. A finding in one library says nothing about the other until
you have checked the same boundary there; check them, since they often implement the same feature.

The libraries version separately: Python releases are tagged `v4.x`/`v3.x`, TypeScript releases
`@prefecthq/fastmcp-ts@1.x`, and Go, Rust and Zig releases `go/v0.x`, `rust/<crate>-v0.x` and
`zig/v0.x`. Derive affected and patched ranges from the affected package's own
history, and reproduce against that package as published. Keep advisories to one
language: an advisory lists only packages from the same library (for example `fastmcp` and
`fastmcp-slim`), each with its own ranges. A flaw in several libraries gets one advisory for each,
in that library's ecosystem (pip, npm, Go or Rust; GitHub has none for Zig, so use "Other"). Titles
start with the library's name, except for Python: "fastmcp-ts:", "fastmcp-go:", "fastmcp-sdk:" or
"fastmcp-zig:".

## Preserve the evidence

Before editing an advisory, export the report, comments, proof of concept, configuration, and
claimed affected versions. Record the reproduced commit and derive affected releases from history.

Keep the investigation read-only until classification. Do not mutate the advisory or prepare a fix
merely because the proof of concept works.

## Reproduce the claim

Never run a script or payload the reporter submitted. Read it, work out what it points at, and write
your own reproduction.

Use the smallest end-to-end reproduction against a supported release. Record:

- defaults, non-default arguments, environment, and deployment assumptions;
- what the attacker controls, what the victim does, and what authority the attacker gains;
- the check or trust boundary allegedly bypassed; and
- whether the attacker's prerequisites already provide equal or greater authority than the claimed
  impact.

A non-default configuration may still be vulnerable; a default may intentionally delegate a
security decision elsewhere.

## Identify the responsible layer

- **FastMCP vulnerability:** FastMCP violates a promised boundary in a supported configuration.
- **FastMCP bug:** FastMCP behaves incorrectly without creating attacker capability.
- **Upstream vulnerability:** The defect belongs to a standard, dependency, identity provider,
  client, proxy, or platform.
- **Insecure deployment:** The operator omits, disables, or delegates a required control without
  supplying the replacement required by its contract.
- **Expected behavior:** The result follows the documented API contract or protocol.
- **Documentation gap:** The implementation follows its intended contract, but the guidance creates
  a reasonable expectation of protection.

Attribute the violated boundary to its owner. Neither a dangerous configuration nor an available
external mitigation decides ownership by itself. Distinguish failure of a primary control from
failure of defense-in-depth.

## Establish FastMCP's contract

Read the code, released documentation, tests, and history. Determine:

1. What FastMCP promises for the exact configuration, supported API, and affected releases.
2. Whether the proof of concept bypasses, disables, or delegates that protection.
3. Whether the behavior follows the implemented protocol despite any stricter FastMCP promise.

If the intended contract remains unclear, ask the subsystem maintainer before accepting the report
or proposing a fix. Current code alone does not define supported product behavior.

## Separate OAuth proxy boundaries

For OAuth proxy reports, check each layer independently:

- Open DCR lets unknown clients register redirects; a matching attacker callback is not a redirect
  validation bypass.
- FastMCP consent binds the downstream client; ordinary upstream consent binds FastMCP's shared app.
- `require_authorization_consent=False` removes consent; `"external"` delegates equivalent consent
  and transaction binding outside FastMCP.
- PKCE protects the verifier, not a code issued for a malicious client's own challenge.
- Redirect allowlists are optional policy and can break hosted clients or open DCR.

## Review the proposed fix independently

A patch can block the proof of concept and still be wrong. Verify that it:

- fixes the violated boundary at its source and enforces the claimed property;
- does not silently change an intentional default or opt-in contract; and
- preserves supported workflows without assuming one replacement control is the only valid design.

Treat a change to the supported product contract as an enhancement requiring maintainer agreement,
independently of the security report.

## Decide whether it needs an advisory and a CVE

An advisory asks everyone downstream to act, so weigh whether this one is worth their time. It
usually is when a realistic attacker gains something in a setup people actually run. It usually
isn't when the attack needs a protection turned off or access that already grants as much; fix those
as ordinary bugs and describe them in the release notes.

A flaw worth an advisory is generally worth a CVE too, even at low severity, because some scanners
only track CVEs. A flaw in a dependency keeps the dependency's own CVE.

## Classification checkpoint

Before any GitHub mutation, state the decisive configuration and affected versions, boundary owner,
realistic impact, and one disposition:

- accept a draft advisory and prepare a private patch;
- request specific missing evidence;
- route as a normal FastMCP bug or upstream issue;
- close as expected behavior or an insecure deployment;
- ask the relevant maintainer to decide the contract.

Separately recommend any documentation or warning clarification warranted by the investigation.

When rejecting a report, acknowledge any valid reproduction and explain the decisive precondition.
