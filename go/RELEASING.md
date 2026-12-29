# Releasing

A Go module is released by pushing a semantic version tag. The Go module
proxy fetches the tagged commit, and `go get` resolves versions from the
proxy. There is no package to build or upload.

The `go/` directory holds several modules: the root module,
`github.com/PrefectHQ/fastmcp/go`, and the nested modules that the
Makefile's `MODULES` lists after it (`oauth`, `otel`, `openapi`, and
`store/redis`). Each has its own `go.mod` and its own tags. Because the
modules live in `go/` of the fastmcp repository, every tag starts with
`go/`: the root's tags are `go/vX.Y.Z`, and a nested module's tags add its
directory, such as `go/oauth/v0.2.0` or `go/store/redis/v0.2.0`. Python's
`vX.Y.Z` tags and TypeScript's tags never collide with them.

Each nested `go.mod` has a `replace` directive that points the root at
`../` (or `../../`), so that in this checkout it builds against the root as
it is now. The directive stays committed: consumers ignore `replace`
directives and get the root version the nested `go.mod` requires. Do not
commit a `go.work` file; `.gitignore` excludes it, and the Makefile sets
`GOWORK=off` so a local one cannot change what the checks see.

Until v1.0.0, a minor release (v0.x.0) may break the API, and a patch
release (v0.x.y) must not.

## Steps

A release tags the root first, because a nested module's `require` must
name a root version that the proxy already serves.

### Release the root module

1. On a branch, set `version` in `version.go` to the new version without
   the leading `v`, for example `0.2.0`.
2. In CHANGELOG.md, rename the `[Unreleased]` section to `[0.2.0] - YYYY-MM-DD`
   with today's date, and add a new, empty `[Unreleased]` section above it.
3. Merge the branch to `main`, and wait for CI to pass on the merge commit.
4. Tag that commit and push the tag:

   ```sh
   git tag -a go/v0.2.0 -m go/v0.2.0
   git push origin go/v0.2.0
   ```

5. Watch the Go release workflow (`../.github/workflows/go-release.yml`). It fails
   if the tag is not a semantic version, if `Version()` does not match the
   tag, if CHANGELOG.md has no section for the version, or if `make check`
   fails. When it passes, it asks proxy.golang.org to fetch the version, so
   pkg.go.dev lists it within a few minutes. Wait until
   `GOPROXY=https://proxy.golang.org go list -m github.com/PrefectHQ/fastmcp/go@v0.2.0`
   succeeds before the next step.
6. Check the GitHub release that the workflow creates from the tag, with the
   CHANGELOG.md section as its notes. It is not marked as the latest release:
   the repository's latest release stays the Python one.

### Release the nested modules

7. On a branch, in each nested module that requires the root, set that
   requirement to the new root version, then tidy:

   ```sh
   (cd oauth && go mod edit -require=github.com/PrefectHQ/fastmcp/go@v0.2.0)
   make tidy
   ```

   `make build-pinned` builds each nested module against the root version
   it requires, with its `replace` dropped, as a consumer would; run it
   before you open the pull request.

   A nested module added before the root had a release that contains the
   packages it needs, such as `store/redis`, requires the placeholder
   `v0.0.0-00010101000000-000000000000`. `make build-pinned` skips such a
   module and prints `skipping <dir>: requires unreleased root`, and
   `go get` of it fails for consumers until its require names a tagged
   root. Bump it in this step like the others. After this step,
   `make build-pinned` must print no `skipping` line:

   ```sh
   (cd store/redis && go mod edit -require=github.com/PrefectHQ/fastmcp/go@v0.2.0)
   ```
8. Merge the branch to `main`, and wait for CI to pass on the merge commit.
9. Tag that commit once for each nested module and push the tags:

   ```sh
   git tag -a go/oauth/v0.2.0 -m go/oauth/v0.2.0
   git push origin go/oauth/v0.2.0
   ```

10. Watch the Go release workflow for each tag. For a nested module it fails
    if the directory is not in `MODULES`, if the module requires a root
    version that has no tag, or if `make check` fails, and otherwise asks
    the proxy to fetch `github.com/PrefectHQ/fastmcp/go/<dir>@<version>`.

A nested module may be released on its own, without a new root release,
when its `require` names a root version that is already tagged.

## When a release is wrong

The module proxy caches a version forever, so a pushed tag cannot be
replaced. Fix the problem in a new patch release. To steer users away from
the bad version, add a `retract` directive for it to that module's go.mod in
the new release, with a comment saying why.

## When Go ships a release

The module supports the two most recent Go releases. When a new one ships,
in one pull request:

- raise the `go` directive in every module's go.mod and in tools/go.mod to
  the older of the two supported releases, for example `go 1.27.0`;
- update the `go` matrix and the `1.27.x` pins in
  `../.github/workflows/go-ci.yml` and `../.github/workflows/go-release.yml`;
- update the versions named in README.md.

Renovate does not make these changes; renovate.json turns them off.
