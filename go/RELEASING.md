# Releasing

A Go module is released by pushing a semantic version tag. The Go module
proxy fetches the tagged commit, and `go get` resolves versions from the
proxy. There is no package to build or upload.

Until v1.0.0, a minor release (v0.x.0) may break the API, and a patch
release (v0.x.y) must not.

## Steps

1. On a branch, set `version` in `version.go` to the new version without
   the leading `v`, for example `0.2.0`.
2. In CHANGELOG.md, rename the `[Unreleased]` section to `[0.2.0] - YYYY-MM-DD`
   with today's date, and add a new, empty `[Unreleased]` section above it.
3. Merge the branch to `main`, and wait for CI to pass on the merge commit.
4. Tag that commit and push the tag:

   ```sh
   git tag -a v0.2.0 -m v0.2.0
   git push origin v0.2.0
   ```

5. Watch the Release workflow (`.github/workflows/release.yml`). It fails
   if the tag is not a semantic version, if `Version()` does not match the
   tag, if CHANGELOG.md has no section for the version, or if `make check`
   fails. When it passes, it asks proxy.golang.org to fetch the version, so
   pkg.go.dev lists it within a few minutes.
6. Create a GitHub release from the tag, with the CHANGELOG.md section as
   its notes.

## When a release is wrong

The module proxy caches a version forever, so a pushed tag cannot be
replaced. Fix the problem in a new patch release. To steer users away from
the bad version, add a `retract` directive for it to go.mod in that new
release, with a comment saying why.

## When Go ships a release

The module supports the two most recent Go releases. When a new one ships,
in one pull request:

- raise the `go` directive in go.mod and tools/go.mod to the older of the
  two supported releases, for example `go 1.27.0`;
- update the `go` matrix and the `1.27.x` pins in
  `.github/workflows/ci.yml` and `.github/workflows/release.yml`;
- update the versions named in README.md.

Renovate does not make these changes; renovate.json turns them off.
