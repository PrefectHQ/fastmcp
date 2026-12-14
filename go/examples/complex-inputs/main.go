// Command complex-inputs validates both nested fields and list lengths.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type (
	shrimp struct {
		Name string `json:"name" maxlength:"10"`
	}
	tank struct {
		Shrimp []shrimp `json:"shrimp"`
	}
	namesArgs struct {
		Tank       tank     `json:"tank"`
		ExtraNames []string `json:"extra_names" maxitems:"10"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("Shrimp Tank")
	fastmcp.AddTool(s, "name_shrimp", func(_ context.Context, in namesArgs) ([]string, error) {
		names := make([]string, 0, len(in.Tank.Shrimp)+len(in.ExtraNames))
		for _, animal := range in.Tank.Shrimp {
			names = append(names, animal.Name)
		}
		return append(names, in.ExtraNames...), nil
	})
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
