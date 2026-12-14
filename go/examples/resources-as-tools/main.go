// Command resources-as-tools lists and reads resources through tool calls.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

type (
	userArgs struct {
		ID string `json:"user_id"`
	}
	fileArgs struct {
		Directory string `json:"directory"`
		Filename  string `json:"filename"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("Resource Tools Demo")
	fastmcp.AddResource(s, "config://app", func(context.Context) (map[string]any, error) {
		return map[string]any{"app_name": "My App", "version": "1.0.0", "debug": false}, nil
	})
	fastmcp.AddResource(s, "readme://main", func(context.Context) (string, error) {
		return "# My Project\n\nRead resources with the read_resource tool.", nil
	})
	fastmcp.AddResourceTemplate(s, "user://{user_id}/profile", func(_ context.Context, in userArgs) (map[string]string, error) {
		return map[string]string{"user_id": in.ID, "name": "User " + in.ID, "email": "user" + in.ID + "@example.com"}, nil
	})
	fastmcp.AddResourceTemplate(s, "file://{directory}/{filename}", func(_ context.Context, in fileArgs) (string, error) {
		return "Contents of " + in.Directory + "/" + in.Filename, nil
	})
	s.AddTransform(transform.ResourcesAsTools())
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
