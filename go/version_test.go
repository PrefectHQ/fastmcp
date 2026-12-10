package fastmcp_test

import (
	"regexp"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// semver is the tag form the Release workflow accepts, without its "v".
var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

func TestVersionIsASemanticVersion(t *testing.T) {
	t.Parallel()

	if got := fastmcp.Version(); !semver.MatchString(got) {
		t.Fatalf("Version() is %q", got)
	}
}

func TestServerReportsTheModuleVersionByDefault(t *testing.T) {
	t.Parallel()
	cs := connect(t, fastmcp.New("s"))

	if got := cs.InitializeResult().ServerInfo.Version; got != fastmcp.Version() {
		t.Fatalf("got %q", got)
	}
}
