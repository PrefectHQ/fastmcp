// Command atproto searches a local ATProto timeline and previews drafts.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type search struct {
	Query string `json:"query"`
}
type draft struct {
	Text string `json:"text"`
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("ATProto")
	posts := []string{"Ada: Learning Rust", "Grace: Writing Go"}
	fastmcp.AddResource(s, "atproto://profile/status", func(context.Context) (string, error) { return "@ada.example.com", nil })
	fastmcp.AddResource(s, "atproto://timeline", func(context.Context) (string, error) { return strings.Join(posts, "\n"), nil })
	fastmcp.AddResource(s, "atproto://notifications", func(context.Context) (string, error) { return "Grace liked your post", nil })
	fastmcp.AddTool(s, "search", func(_ context.Context, in search) (string, error) {
		var matches []string
		for _, post := range posts {
			if strings.Contains(strings.ToLower(post), strings.ToLower(in.Query)) {
				matches = append(matches, post)
			}
		}
		return strings.Join(matches, "\n"), nil
	}, fastmcp.ReadOnly())
	fastmcp.AddTool(s, "post", func(_ context.Context, in draft) (string, error) {
		return "Draft: " + in.Text, nil
	}, fastmcp.Description("Preview a draft without publishing."))
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
