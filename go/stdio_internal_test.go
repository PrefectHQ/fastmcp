package fastmcp

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK refuses a line this long, so stdioReader must not buffer all of
// it, and must still track the requests on the lines after it.
func TestStdioReaderDropsOverlongLine(t *testing.T) {
	t.Parallel()
	calls := newStdioCalls(time.Hour)
	// Closed, so that the read at EOF returns without waiting for the
	// request to be answered.
	calls.close()
	overlong := strings.Repeat(" ", mcp.DefaultMaxLineLength+1)
	r := &stdioReader{r: io.NopCloser(strings.NewReader(overlong + "\n" + `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")), calls: calls}
	buf := make([]byte, 64*1024)
	largest := 0

	for {
		if _, err := r.Read(buf); err != nil {
			break
		}
		largest = max(largest, len(r.partial))
	}

	id, _ := jsonrpc.MakeID(float64(1))
	if largest > mcp.DefaultMaxLineLength || !calls.pending[id] {
		t.Fatalf("buffered %d bytes; pending %v", largest, calls.pending)
	}
}
