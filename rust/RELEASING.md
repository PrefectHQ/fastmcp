# Releasing

fastmcp-rs is not published to crates.io yet.  Users install it from this
Git repository, as the README shows, and no release process runs today.

## How releases will work

[release-plz](https://release-plz.dev) automates releases through
`../.github/workflows/rust-release.yml`, configured by `release-plz.toml`.  On every
push to `main` it does two things:

1. Opens or updates a release pull request that bumps the crate versions and
   adds the release's entry to `CHANGELOG.md`, written from the commits since
   the last release.  It runs `cargo semver-checks` against the last
   crates.io release; when that finds a breaking API change, release-plz
   chooses a breaking version bump and lists the change in the pull request.
2. When a release pull request merges, publishes the changed crates to
   crates.io, tags the release, and creates a GitHub release.

`fastmcp-rs` and `fastmcp-rs-macros` always release together at the same
version, because `fastmcp-rs` requires the exact version of the macros crate.

## Turning on publishing

Both workflow jobs skip themselves until the repository has a
`CARGO_REGISTRY_TOKEN` secret.  To turn publishing on:

1. Decide the crate names to publish under.  `fastmcp` and `fastmcp-rs` on
   crates.io belong to other projects, so publishing needs new names.
2. Create a crates.io API token with the `publish-new` and `publish-update`
   scopes, and store it as the `CARGO_REGISTRY_TOKEN` repository secret.
3. In the repository settings, allow GitHub Actions to create pull requests.
4. After the first publish, configure crates.io trusted publishing for this
   workflow and remove the token, so CI holds no long-lived credential.

Pull requests opened with the default `GITHUB_TOKEN` do not trigger CI.  To
run CI on release pull requests, give release-plz a GitHub App token instead.

## Semver checks

CI does not run `cargo semver-checks` on pull requests.  It compares the
current API with a published baseline, and none exists until the first
crates.io release.  release-plz runs it for each release pull request once
that baseline exists.
