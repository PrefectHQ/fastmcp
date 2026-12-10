# Security policy

## Supported versions

This module is pre-release. Only the latest commit on `main` receives
security fixes until v1.0.0 is tagged.

## Reporting a vulnerability

Report vulnerabilities privately through
[GitHub's security advisory form](https://github.com/prefectlabs/fastmcp-go/security/advisories/new).
Do not open a public issue for a security problem.

Include the affected version or commit, the steps to reproduce the problem,
and its impact as you understand it.

## Scope

Reports about the code in this repository are in scope. These are out of
scope:

- Vulnerabilities in a dependency or in the MCP specification. Report those
  upstream; we update our requirements once a fix is released.
- Problems that require the attacker to already control the MCP server's
  host or configuration.

## What happens after you report

1. We confirm whether the report affects this module.
2. We develop and test a fix on a private branch.
3. We request a CVE through the GitHub advisory when one is warranted.
4. We publish the advisory and tag a release with the fix.
5. We credit you in the advisory, unless you ask us not to.
