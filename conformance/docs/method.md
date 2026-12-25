# How the suite decides

The suite has to stay cheap as languages are added. These are the rules that keep it that way.

## A check is written once

If every language had its own test for progress notifications, five languages would mean five tests that drift apart. A case is instead one request and a pattern for the answer. The same case runs against every server, in both protocol eras, over HTTP and stdio. Adding a language adds no cases, and adding a case usually adds no code.

A pattern names only what matters. Fields it leaves out are free to differ, such as the wording of an error.

## Every answer has one judge

Comparing implementations with each other says that two of them differ, not which one is wrong, and the number of comparisons grows with the square of the number of languages.

- **Servers are judged on the wire.** The driver writes the JSON-RPC itself, with no MCP library, so a client can't hide what a server really sent. It can also send what a correct client never would, such as a header that disagrees with the body.
- **Clients are judged against the wire.** The driver already knows what a server answered, so each client calls the same server and must report the same thing. Other client cases use a scripted server that sends exactly what the case says, including answers no FastMCP server would give. A client group gets one scripted server for each name.

A failure therefore names one implementation and one side of it. Two languages work together because each agrees with the wire, and the run also drives every client against every server to confirm it.

## An expectation needs a source

A case says what must happen only when the MCP specification or our own documentation says so. If neither does, there is nothing to enforce yet. Decide what should happen, write it down, and then add the case.

Generated input finds those gaps. Each run sends seeded, made-up arguments to every server. An echoed string has to come back unchanged. Where two implementations treat the same arguments differently, the run prints the difference and does not fail. A person settles it once, as a case.

## Failures can't pile up quietly

A real failure that we haven't fixed goes on the known list with the reason. The run fails on any failure that isn't listed, and on any listed failure that now passes. A feature that a language doesn't have at all is marked as excluded, with the reason, and its cases don't run there.

## It stays fast

Most of a run is processes starting. Each implementation starts once per transport, everything runs at the same time, and a request takes a few milliseconds. Keep it that way: no case should wait on a clock, and an agent's command should start a built program, not build one.

If a server stops answering, the driver gives up on it after one timeout and fails the rest of its cases, so a hang costs seconds.
