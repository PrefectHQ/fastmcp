// Command smart-home mounts simulated Hue and Fire TV controllers on a hub.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type lightArgs struct {
	On bool `json:"on"`
}
type appArgs struct {
	App string `json:"app"`
}

func lights() *fastmcp.Server {
	s := fastmcp.New("Hue")
	var mu sync.Mutex
	status := "off"
	fastmcp.AddTool(s, "set_light", func(_ context.Context, in lightArgs) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		status = "off"
		if in.On {
			status = "on"
		}
		return status, nil
	})
	fastmcp.AddTool(s, "read_lights", func(context.Context, struct{}) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return status, nil
	}, fastmcp.ReadOnly())
	return s
}

func television() *fastmcp.Server {
	s := fastmcp.New("Fire TV")
	var mu sync.Mutex
	status := "Home"
	launch := func(app string) string {
		mu.Lock()
		defer mu.Unlock()
		status = app
		return status
	}
	fastmcp.AddTool(s, "launch_app", func(_ context.Context, in appArgs) (string, error) {
		return launch(in.App), nil
	})
	fastmcp.AddTool(s, "press_home", func(context.Context, struct{}) (string, error) {
		return launch("Home"), nil
	})
	fastmcp.AddTool(s, "read_status", func(context.Context, struct{}) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return status, nil
	}, fastmcp.ReadOnly())
	return s
}

func newServer() *fastmcp.Server {
	hub := fastmcp.New("Smart home")
	hub.Mount(lights(), fastmcp.WithNamespace("hue"))
	hub.Mount(television(), fastmcp.WithNamespace("fire_tv"))
	return hub
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
