package fastmcp

// version is the release of this module. RELEASING.md describes when to
// change it, and the Release workflow fails if it does not match the tag.
const version = "0.0.0-dev"

// Version returns the release of this module, without a leading "v".
func Version() string {
	return version
}
