package fastmcp_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// stdinScript is standard input that holds the given lines and then ends.
// It closes drained when it returns io.EOF, so a handler can wait until the
// server has read the end of its input.
type stdinScript struct {
	r       io.Reader
	drained chan struct{}
}

func newStdinScript(lines ...string) *stdinScript {
	return &stdinScript{r: strings.NewReader(strings.Join(lines, "\n") + "\n"), drained: make(chan struct{})}
}

// withDataAtEOF makes the script return its last bytes together with
// io.EOF, as some readers do, and io.EOF alone after that.
func (s *stdinScript) withDataAtEOF() *stdinScript {
	s.r = iotest.DataErrReader(s.r)
	return s
}

func (s *stdinScript) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n == 0 && errors.Is(err, io.EOF) {
		select {
		case <-s.drained:
		default:
			close(s.drained)
		}
	}
	return n, err
}

func (s *stdinScript) Close() error { return nil }

// stdoutRecord is standard output that keeps what the server writes.
type stdoutRecord struct{ bytes.Buffer }

func (*stdoutRecord) Close() error { return nil }

// responseIDs returns the IDs of the responses in out, sorted.
func (o *stdoutRecord) responseIDs(t *testing.T) []string {
	t.Helper()
	ids := []string{}
	lines := bufio.NewScanner(&o.Buffer)
	for lines.Scan() {
		msg, err := jsonrpc.DecodeMessage(lines.Bytes())
		if err != nil {
			t.Fatalf("%v: %s", err, lines.Bytes())
		}
		if resp, ok := msg.(*jsonrpc.Response); ok {
			ids = append(ids, fmt.Sprint(resp.ID.Raw()))
		}
	}
	slices.Sort(ids)
	return ids
}

// stdioMeta is the _meta every 2026-07-28 request carries.
const stdioMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

func stdioCall(id, method, params string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"method":"` + method + `","params":{` + stdioMeta + params + `}}`
}

func stdioCancel(id string) string {
	return `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":` + id + `}}`
}

// newEOFServer returns a server with a tool, wait_for_eof, that returns
// only after the server has read the end of in.
func newEOFServer(in *stdinScript) *fastmcp.Server {
	s := fastmcp.New("stdio", withTestStateKey())
	fastmcp.AddTool(s, "wait_for_eof", func(context.Context, struct{}) (string, error) {
		<-in.drained
		return "done", nil
	})
	return s
}

func TestRunAnswersStdioRequestsReadBeforeEOF(t *testing.T) {
	t.Parallel()
	waitForEOF := `,"name":"wait_for_eof","arguments":{}`
	cases := []struct {
		name string
		in   *stdinScript
		want []string
	}{
		{"one request", newStdinScript(stdioCall("1", "tools/list", "")), []string{"1"}},
		{"a handler still running at EOF", newStdinScript(stdioCall("1", "tools/call", waitForEOF)), []string{"1"}},
		{"the last bytes arrive with EOF", newStdinScript(stdioCall("1", "tools/call", waitForEOF)).withDataAtEOF(), []string{"1"}},
		{
			"several requests",
			newStdinScript(stdioCall("1", "tools/call", waitForEOF), stdioCall(`"two"`, "tools/list", ""), stdioCall("3", "tools/call", waitForEOF)),
			[]string{"1", "3", "two"},
		},
		{"lines ending in CRLF", newStdinScript(stdioCall("1", "tools/call", waitForEOF)+"\r", stdioCall("2", "tools/list", "")+"\r"), []string{"1", "2"}},
		{"only notifications", newStdinScript(stdioCancel("1"), `{"jsonrpc":"2.0","method":"notifications/initialized"}`), []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in, out := tc.in, &stdoutRecord{}

			err := newEOFServer(in).Run(t.Context(), fastmcp.WithIO(in, out))

			if got := out.responseIDs(t); err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("Run returned %v; responses %v, want %v", err, got, tc.want)
			}
		})
	}
}

// A cancelled request may get no response, so Run must not wait for one.
// Whether the SDK drops the response depends on whether the request was
// dispatched before the cancellation arrived, so only Run's return is
// checked.
func TestRunReturnsAfterEOFWithACancelledRequest(t *testing.T) {
	t.Parallel()
	in := newStdinScript(stdioCall("1", "tools/call", `,"name":"wait_for_eof","arguments":{}`), stdioCancel("1"))

	err := newEOFServer(in).Run(t.Context(), fastmcp.WithIO(in, &stdoutRecord{}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunStopsStdioWhenContextEndsAfterEOF(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	started, release := make(chan struct{}), make(chan struct{})
	s := fastmcp.New("stdio", withTestStateKey())
	fastmcp.AddTool(s, "wait_for_release", func(context.Context, struct{}) (string, error) {
		close(started)
		<-release
		return "", nil
	})
	in := newStdinScript(stdioCall("1", "tools/call", `,"name":"wait_for_release","arguments":{}`))
	done := runInBackground(ctx, s, fastmcp.WithIO(in, &stdoutRecord{}))
	<-started
	<-in.drained

	cancel()
	close(release)

	if err := <-done; err != nil {
		t.Fatalf("got %v", err)
	}
}
