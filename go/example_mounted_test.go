package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleMounted() {
	where := func(ctx context.Context, _ struct{}) (string, error) {
		if fastmcp.Mounted(ctx) {
			return "called through the server it is mounted on", nil
		}
		return "called directly", nil
	}
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "where", where)
	parent := fastmcp.New("parent")
	parent.Mount(child, fastmcp.WithNamespace("child"))

	ctx := context.Background()
	for _, call := range []struct {
		s    *fastmcp.Server
		tool string
	}{{child, "where"}, {parent, "child_where"}} {
		c, err := client.Connect(ctx, call.s.InMemory())
		if err != nil {
			log.Fatal(err)
		}
		got, err := client.CallToolAs[string](ctx, c, call.tool, nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(got)
		_ = c.Close()
	}
	// Output:
	// called directly
	// called through the server it is mounted on
}

func ExampleRequestSink_stateTTL() {
	// A background task kept for an hour keeps the request state of its
	// input rounds valid for that hour, however short the server's
	// WithStateTTL is.
	sink := fastmcp.RequestSink{StateTTL: time.Hour}
	ctx := fastmcp.Detach(context.Background(), fastmcp.RequestSnapshot{ID: "task-1"}, sink)

	fmt.Println(fastmcp.RequestID(ctx), sink.StateTTL)
	// Output: task-1 1h0m0s
}
