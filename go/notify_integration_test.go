package fastmcp_test

import (
	"context"
	"reflect"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// report sends one log record and one progress notification.
func report(ctx context.Context) (string, error) {
	fastmcp.Logger(ctx).Info("working")
	fastmcp.Progress(ctx, 1, 2, "half")
	return "reported", nil
}

// checkReported fails the test unless r holds exactly the log record and
// the progress notification that report sends.
func checkReported(t *testing.T, r *fastmcptest.Recorder) {
	t.Helper()
	if err := r.Wait(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	logs, progress := r.Logs(), r.Progress()
	if len(logs) != 1 || logs[0].Level != "info" {
		t.Fatalf("logs %+v", logs)
	}
	if !reflect.DeepEqual(logs[0].Data, map[string]any{"msg": "working", "extra": nil}) {
		t.Fatalf("log data %v", logs[0].Data)
	}
	if len(progress) != 1 || progress[0].Progress != 1 || progress[0].Total != 2 || progress[0].Message != "half" {
		t.Fatalf("progress %+v", progress)
	}
}

func TestLogsAndProgressArriveOnEveryTransport(t *testing.T) {
	t.Parallel()
	for _, component := range componentCalls {
		t.Run(component.kind, func(t *testing.T) {
			t.Parallel()
			for _, tr := range fastmcptest.Transports() {
				t.Run(tr.Name, func(t *testing.T) {
					t.Parallel()
					r := fastmcptest.NewRecorder()
					c := tr.Connect(t, integrationServer(), r.Options()...)

					got, err := component.call(t.Context(), c, "report")

					if err != nil || got != "reported" {
						t.Fatalf("got %q, %v", got, err)
					}
					checkReported(t, r)
				})
			}
		})
	}
}
