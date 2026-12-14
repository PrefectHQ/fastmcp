package tasks

import (
	"fmt"
	"time"
)

// A Mode says when a tool's calls run as background tasks, as Python
// FastMCP's TaskConfig mode does.
type Mode string

const (
	// Forbidden runs every call at once, as if the tool had no mode.
	Forbidden Mode = "forbidden"
	// Optional runs a call as a task when the client declared the tasks
	// extension on it, and at once otherwise.
	Optional Mode = "optional"
	// Required runs every call as a task, and refuses a client that did
	// not declare the tasks extension with the protocol's
	// missing-capability error (-32021).
	Required Mode = "required"
)

// The first three defaults are Python FastMCP's: a task is polled every
// 5 seconds, and kept for 15 minutes after it stops running; 10 tasks run
// at once. Python FastMCP has no limit on how many tasks it holds; these
// limits keep one caller, or all the callers without a token, who share
// a keyspace, from filling the server's memory.
const (
	defaultPollInterval = 5 * time.Second
	defaultTTL          = 15 * time.Minute
	defaultConcurrency  = 10
	defaultMaxTasks     = 1000
	defaultMaxPerCaller = 100
)

// An Option configures the extension that [New] returns.
type Option func(*config)

// A ToolOption configures how one tool runs as a task.
type ToolOption func(*toolConfig)

type config struct {
	tools        map[string]toolConfig
	ttl          time.Duration
	concurrency  int
	maxTasks     int
	maxPerCaller int
}

type toolConfig struct {
	mode         Mode
	pollInterval time.Duration
}

// Tool declares how the calls of the tool named name run: as tasks, as
// [Optional] or [Required] say, or at once, as [Forbidden] says. A tool
// the extension has no Tool option for runs at once, unless a server
// mounted on this one has a tasks extension with a Tool option for it.
// The name is the one before this extension's server transforms it:
// the tool's own name on a mounted server, and the namespaced name on the
// server it is mounted on, where a Tool option wins over the mounted
// server's. Python FastMCP declares this on the tool, as task=True or a
// TaskConfig.
func Tool(name string, mode Mode, opts ...ToolOption) Option {
	return func(c *config) {
		tc := toolConfig{mode: mode, pollInterval: defaultPollInterval}
		for _, o := range opts {
			o(&tc)
		}
		c.tools[name] = tc
	}
}

// PollInterval sets how often the client is asked to poll the tool's
// tasks, which it reads as pollIntervalMs. The default is 5 seconds.
func PollInterval(d time.Duration) ToolOption {
	return func(c *toolConfig) { c.pollInterval = d }
}

// TTL sets how long a task is kept after it stops running: after it
// ends, or after it starts waiting for input. A client sees it as the
// task's ttlMs, and after it, tasks/get answers that the task is not
// found. The default is 15 minutes, as Python FastMCP's
// FASTMCP_DOCKET_EXECUTION_TTL.
func TTL(d time.Duration) Option {
	return func(c *config) { c.ttl = d }
}

// Concurrency sets how many tasks run at once; the others wait, working,
// until one ends. The default is 10, as Python FastMCP's
// FASTMCP_DOCKET_CONCURRENCY.
func Concurrency(n int) Option {
	return func(c *config) { c.concurrency = n }
}

// MaxTasks sets how many tasks the extension holds at once, in every
// state, until each one's TTL ends; a call that would make one more is
// refused with error -32000. The default is 1000.
func MaxTasks(n int) Option {
	return func(c *config) { c.maxTasks = n }
}

// MaxTasksPerCaller sets how many tasks one caller holds at once, in
// every state, until each one's TTL ends; a call that would make one more
// is refused with error -32000. A caller is a token's client ID and
// subject, and every caller without a token is one caller. The default is
// 100.
func MaxTasksPerCaller(n int) Option {
	return func(c *config) { c.maxPerCaller = n }
}

// newConfig applies opts and panics on a value the extension cannot use.
func newConfig(opts []Option) config {
	c := config{
		tools: map[string]toolConfig{}, ttl: defaultTTL, concurrency: defaultConcurrency,
		maxTasks: defaultMaxTasks, maxPerCaller: defaultMaxPerCaller,
	}
	for _, o := range opts {
		o(&c)
	}
	if c.ttl <= 0 {
		panic(fmt.Sprintf("tasks: TTL must be positive, not %v", c.ttl))
	}
	if c.concurrency < 1 {
		panic(fmt.Sprintf("tasks: Concurrency must be at least 1, not %d", c.concurrency))
	}
	if c.maxTasks < 1 || c.maxPerCaller < 1 {
		panic(fmt.Sprintf("tasks: MaxTasks and MaxTasksPerCaller must be at least 1, not %d and %d", c.maxTasks, c.maxPerCaller))
	}
	for name, tc := range c.tools {
		switch tc.mode {
		case Forbidden, Optional, Required:
		default:
			panic(fmt.Sprintf("tasks: tool %q has mode %q; use Forbidden, Optional, or Required", name, tc.mode))
		}
		if tc.pollInterval <= 0 {
			panic(fmt.Sprintf("tasks: tool %q has a poll interval of %v; it must be positive", name, tc.pollInterval))
		}
	}
	return c
}
