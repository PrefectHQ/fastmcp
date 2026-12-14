// Command task-elicitation pauses a dinner planning task for a form response.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

type preferences struct {
	Cuisine    string `json:"cuisine"`
	Vegetarian bool   `json:"vegetarian"`
}

func newServer() *fastmcp.Server {
	ext := tasks.New(tasks.Tool("plan_dinner", tasks.Required, tasks.PollInterval(100*time.Millisecond)))
	s := fastmcp.New("Task Elicitation Demo", fastmcp.WithExtension(ext))
	fastmcp.AddTool(s, "plan_dinner", func(ctx context.Context, _ struct{}) (string, error) {
		// Elicit ends the first leg. The same key retrieves the answer on re-entry.
		answer, err := fastmcp.Elicit[preferences](ctx, "prefs", "What kind of dinner are you in the mood for?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() {
			return "Dinner cancelled!", nil
		}
		menu := answer.Value.Cuisine
		if answer.Value.Vegetarian {
			menu = "vegetarian " + menu
		}
		return "Tonight's menu: a lovely " + menu + " dinner!", nil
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
