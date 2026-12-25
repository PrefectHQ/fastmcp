package tasks_test

import (
	"testing"
	"time"

	"github.com/PrefectHQ/fastmcp/go/tasks"
)

func TestNewPanicsOnAValueItCannotUse(t *testing.T) {
	t.Parallel()
	cases := map[string][]tasks.Option{
		"ttl":           {tasks.TTL(0)},
		"concurrency":   {tasks.Concurrency(0)},
		"max tasks":     {tasks.MaxTasks(0)},
		"per caller":    {tasks.MaxTasksPerCaller(0)},
		"mode":          {tasks.Tool("sum", "sometimes")},
		"poll interval": {tasks.Tool("sum", tasks.Optional, tasks.PollInterval(-time.Second))},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("New did not panic")
				}
			}()

			tasks.New(opts...)
		})
	}
}

func TestStoppingAnExtensionThatNeverStartedDoesNothing(t *testing.T) {
	t.Parallel()

	err := tasks.New().Stop(t.Context())
	if err != nil {
		t.Fatal(err)
	}
}
