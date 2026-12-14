// Command tasks reports progress from a background computation.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

type work struct {
	Label    string `json:"label"`
	Duration int    `json:"duration" jsonschema:"Seconds to run, from 1 through 60"`
}

func newServer() *fastmcp.Server {
	ext := tasks.New(tasks.Tool("slow_computation", tasks.Required, tasks.PollInterval(100*time.Millisecond)))
	s := fastmcp.New("Tasks Example", fastmcp.WithExtension(ext))
	fastmcp.AddTool(s, "slow_computation", func(ctx context.Context, in work) (string, error) {
		if in.Duration < 1 || in.Duration > 60 {
			return "", fastmcp.Errorf("duration must be between 1 and 60 seconds")
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for elapsed := 1; elapsed <= in.Duration; elapsed++ {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-ticker.C:
				fastmcp.Progress(ctx, float64(elapsed), float64(in.Duration), fmt.Sprintf("%s: %d/%ds", in.Label, elapsed, in.Duration))
			}
		}
		return fmt.Sprintf("%s finished in %ds", in.Label, in.Duration), nil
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
