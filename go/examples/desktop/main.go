// Command desktop lists a bundled sample desktop directory.
package main

import (
	"context"
	"embed"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

//go:embed Desktop
var desktop embed.FS

type (
	numbers struct {
		A int `json:"a"`
		B int `json:"b"`
	}
	nameArgs struct {
		Name string `json:"name"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("Demo")
	fastmcp.AddResource(s, "dir://desktop", func(context.Context) ([]string, error) {
		entries, err := desktop.ReadDir("Desktop")
		if err != nil {
			return nil, err
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names, nil
	})
	fastmcp.AddResourceTemplate(s, "greeting://{name}", func(_ context.Context, in nameArgs) (string, error) { return "Hello, " + in.Name + "!", nil })
	fastmcp.AddTool(s, "add", func(_ context.Context, in numbers) (int, error) { return in.A + in.B, nil })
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
