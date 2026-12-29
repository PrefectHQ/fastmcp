package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/iotest"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// setTo returns a lookup function that finds every variable set to value.
func setTo(value string) func(string) (string, bool) {
	return func(string) (string, bool) { return value, true }
}

func TestTheMaskVariableReadsABooleanAsPythonDoes(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"true": true, "TRUE": true, "1": true, "yes": true, "on": true, "t": true, "y": true,
		"false": false, "0": false, "no": false, "off": false, "f": false, "n": false, "Off": false,
	}
	for value, want := range cases {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			got, err := maskErrorDetailsSetting(setTo(value))

			if err != nil || got != want {
				t.Fatalf("got %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestAnUnsetMaskVariableMasksNothing(t *testing.T) {
	t.Parallel()

	got, err := maskErrorDetailsSetting(func(string) (string, bool) { return "", false })

	if err != nil || got {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestAMaskValueThatIsNotABooleanIsAnError(t *testing.T) {
	t.Parallel()
	cases := []string{"", "maybe", "2", " true ", "1.0", "enabled"}
	for _, value := range cases {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			_, err := maskErrorDetailsSetting(setTo(value))

			if err == nil || err.Error() != `fastmcp: FASTMCP_MASK_ERROR_DETAILS is "`+value+`"; want 1, true, t, yes, y, on, 0, false, f, no, n, or off, in any case` {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestTheDefaultBodyLimitIs4MiB(t *testing.T) {
	t.Parallel()

	if got := (handlerConfig{}).bodyLimit(); got != 4<<20 {
		t.Fatalf("got %d", got)
	}
}

func TestABodyThatCannotBeReadGets400(t *testing.T) {
	t.Parallel()
	s := New("s")
	h := s.posted(http.NotFoundHandler(), 1024)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", iotest.ErrReader(errors.New("broken")))
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest || rec.Body.String() != "failed to read body\n" {
		t.Fatalf("got %d %q", rec.Code, rec.Body)
	}
}

// slotted returns a statusWriter over a recorder for the request with ID
// 7, with a refusal with code -32020 and status in its slot.
func slotted(t *testing.T, status int) (*statusWriter, *httptest.ResponseRecorder) {
	t.Helper()
	ctx, slot := withStatusSlot(t.Context())
	if status != 0 {
		_ = refuseWithStatus(ctx, status, &jsonrpc.Error{Code: mcp.CodeHeaderMismatch})
	}
	rec := httptest.NewRecorder()
	return &statusWriter{ResponseWriter: rec, slot: slot, id: json.RawMessage("7")}, rec
}

func TestTheSlotsStatusReplacesTheSDKs200WithTheErrorAsJSON(t *testing.T) {
	t.Parallel()
	w, rec := slotted(t, http.StatusBadRequest)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	refusal := `{"jsonrpc":"2.0","id":7,"error":{"code":-32020,"message":"m"}}`
	event := []byte("event: message\ndata: " + refusal + "\n\n")

	w.WriteHeader(http.StatusOK)
	w.Flush()
	n, err := w.Write(event)

	if err != nil || n != len(event) || rec.Code != http.StatusBadRequest || rec.Body.String() != refusal ||
		rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("X-Accel-Buffering") != "" || rec.Flushed {
		t.Fatalf("got %d, %v; %d %q %v", n, err, rec.Code, rec.Body, rec.Header())
	}
}

func TestOnlyTheRefusalsOwnErrorGetsTheSlotsStatus(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		data   string
		id     json.RawMessage
		status int
	}{
		"the refusal":        {`{"jsonrpc":"2.0","id":7,"error":{"code":-32020}}`, json.RawMessage("7"), http.StatusBadRequest},
		"its ID spaced":      {`{"id": 7 ,"error":{"code":-32020}}`, json.RawMessage(" 7"), http.StatusBadRequest},
		"a result":           {`{"jsonrpc":"2.0","id":7,"result":{}}`, json.RawMessage("7"), http.StatusOK},
		"another error":      {`{"id":7,"error":{"code":-32603}}`, json.RawMessage("7"), http.StatusOK},
		"another request's":  {`{"id":8,"error":{"code":-32020}}`, json.RawMessage("7"), http.StatusOK},
		"a notification":     {`{"method":"notifications/progress"}`, json.RawMessage("7"), http.StatusOK},
		"not JSON":           {`x`, json.RawMessage("7"), http.StatusOK},
		"a POST without IDs": {`{"id":7,"error":{"code":-32020}}`, nil, http.StatusOK},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, rec := slotted(t, http.StatusBadRequest)
			w.id = c.id
			event := "event: message\ndata: " + c.data + "\n\n"

			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(event))

			if rec.Code != c.status || c.status == http.StatusOK && rec.Body.String() != event {
				t.Fatalf("got %d %q", rec.Code, rec.Body)
			}
		})
	}
}

func TestAStatusWriterWithAnEmptySlotPassesEverythingThrough(t *testing.T) {
	t.Parallel()
	w, rec := slotted(t, 0)

	_, _ = w.Write([]byte("data: a\n\n"))
	w.WriteHeader(http.StatusTeapot)
	w.Flush()

	if w.status != http.StatusOK || rec.Code != http.StatusOK || rec.Body.String() != "data: a\n\n" || !rec.Flushed || w.Unwrap() != rec {
		t.Fatalf("got %d %d %q", w.status, rec.Code, rec.Body)
	}
}

func TestAStatusOtherThan200IsNotReplaced(t *testing.T) {
	t.Parallel()
	w, rec := slotted(t, http.StatusBadRequest)

	w.WriteHeader(http.StatusNotFound)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d", rec.Code)
	}
}

// failingWriter fails every write.
type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("gone") }

func TestAFailedWriteOfTheReplacedErrorIsReported(t *testing.T) {
	t.Parallel()
	w, _ := slotted(t, http.StatusBadRequest)
	w.ResponseWriter = failingWriter{httptest.NewRecorder()}

	n, err := w.Write([]byte(`data: {"id":7,"error":{"code":-32020}}` + "\n\n"))

	if n != 0 || err == nil {
		t.Fatalf("got %d, %v", n, err)
	}
}

func TestAFailedWriteOfALegacyVersionErrorIsReported(t *testing.T) {
	t.Parallel()
	w, _ := slotted(t, 0)
	w.legacy = "2025-11-25"
	w.ResponseWriter = failingWriter{httptest.NewRecorder()}
	w.WriteHeader(http.StatusBadRequest)

	n, err := w.Write([]byte(`{"id":7,"error":{"code":-32022}}`))

	if n != 0 || err == nil {
		t.Fatalf("got %d, %v", n, err)
	}
}

func TestSSEDataJoinsTheDataLines(t *testing.T) {
	t.Parallel()

	got := sseData([]byte("event: message\nid: 1\ndata: {\"a\":\ndata:1}\n\n"))

	if string(got) != "{\"a\":\n1}" {
		t.Fatalf("got %q", got)
	}
}

// reached is a method handler that reports whether it ran and whether its
// context had ended.
func reached(ran *string) mcp.MethodHandler {
	return func(ctx context.Context, method string, _ mcp.Request) (mcp.Result, error) {
		*ran = method
		if ctx.Err() != nil {
			*ran += " ended"
		}
		return nil, nil
	}
}

func TestHTTPScopeDropsOnlyTheNotificationsTheEndpointDelivers(t *testing.T) {
	t.Parallel()
	delivered := context.WithValue(t.Context(), deliveredKey{}, true)
	cases := map[string]struct {
		ctx    context.Context
		method string
		want   string
	}{
		"delivered notification": {delivered, "notifications/progress", ""},
		"request on its POST":    {delivered, "tools/call", "tools/call"},
		"other notification":     {t.Context(), "notifications/progress", "notifications/progress"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ran string

			_, _ = httpScope(reached(&ran))(c.ctx, c.method, nil)

			if ran != c.want {
				t.Fatalf("got %q", ran)
			}
		})
	}
}

func TestHTTPScopeEndsAListenWhenRunStops(t *testing.T) {
	t.Parallel()
	stopping := make(chan struct{})
	close(stopping)
	ctx := context.WithValue(t.Context(), stoppingKey{}, (<-chan struct{})(stopping))
	var ran string
	listen := httpScope(func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		<-ctx.Done()
		return reached(&ran)(ctx, method, req)
	})

	_, _ = listen(ctx, "subscriptions/listen", nil)

	if ran != "subscriptions/listen ended" || ctx.Err() != nil {
		t.Fatalf("got %q", ran)
	}
}
