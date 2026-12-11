package fastmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProxyCommand returns the target of a backend program that speaks MCP on
// its standard input and output, started as name with args. The proxy
// starts it on the first request it forwards, and every request shares
// that connection until the server shuts down; when the program exits,
// the next request starts it again, after a delay that grows while it
// keeps failing. Its standard error goes to this process's standard
// error.
//
// The program gets only the environment variables Python's MCP SDK
// passes, those a program needs to find its tools and its user, and those
// [WithCommandEnv] adds: on Windows, APPDATA, HOMEDRIVE, HOMEPATH,
// LOCALAPPDATA, PATH, PATHEXT, PROCESSOR_ARCHITECTURE, SYSTEMDRIVE,
// SYSTEMROOT, TEMP, USERNAME, and USERPROFILE, and elsewhere HOME,
// LOGNAME, PATH, SHELL, TERM, and USER. The rest of this process's
// environment, which may hold its secrets, does not reach the program.
//
// A program that has not answered the proxy's discovery within a minute,
// or the time [WithCommandStartTimeout] sets, is killed, and the requests
// waiting for it fail. A request whose context ends stops waiting, and
// when no request is waiting, the start stops too. Shutting the server
// down closes the program's input and waits for it to exit, and kills it
// when the shutdown's context ends first.
//
// The backend's log messages carry no request, so the proxy sends each
// one to the latest of the requests it is forwarding. They reach the
// right client only when requests do not overlap. Progress is matched by
// its token, so it always reaches the right client.
func ProxyCommand(name string, args []string, opts ...ProxyCommandOption) ProxyTarget {
	cfg := commandConfig{startTimeout: defaultCommandStartTimeout}
	for _, o := range opts {
		o(&cfg)
	}
	return ProxyTarget{shared: true, startTimeout: cfg.startTimeout, open: func(_ context.Context, b *backendSession) mcp.Transport {
		// The program outlives the request that starts it, so it gets no
		// context; the proxy kills it itself.
		cmd := exec.Command(name, args...) //nolint:gosec,noctx // G204: the caller chooses the program; see above
		cmd.Env = append(defaultCommandEnv(os.LookupEnv), cfg.env...)
		cmd.Dir = cfg.dir
		cmd.Stderr = os.Stderr
		return commandTransport{cmd: cmd, session: b}
	}}
}

// A ProxyCommandOption configures the program [ProxyCommand] starts.
type ProxyCommandOption func(*commandConfig)

type commandConfig struct {
	env          []string
	dir          string
	startTimeout time.Duration
}

// defaultCommandStartTimeout is how long a program may take to start and
// answer, long enough for a launcher such as npx or uvx that downloads the
// program first.
const defaultCommandStartTimeout = time.Minute

// WithCommandEnv adds environment variables, each as "KEY=value", to the
// few the program gets. A later value of a key replaces an earlier one.
// It panics on an entry without "=", with an empty key, or with a NUL
// byte, which the program could not read as the variable it names.
func WithCommandEnv(env ...string) ProxyCommandOption {
	for _, entry := range env {
		if key, _, ok := strings.Cut(entry, "="); !ok || key == "" || strings.ContainsRune(entry, 0) {
			panic(fmt.Sprintf("fastmcp: WithCommandEnv(%q): an entry is KEY=value", entry))
		}
	}
	env = slices.Clone(env)
	return func(c *commandConfig) { c.env = append(c.env, env...) }
}

// WithCommandDir starts the program in dir instead of this process's
// working directory.
func WithCommandDir(dir string) ProxyCommandOption {
	return func(c *commandConfig) { c.dir = dir }
}

// WithCommandStartTimeout sets how long the program may take to start and
// answer the proxy's discovery before the proxy kills it. The default is
// one minute, and 0 sets no limit.
func WithCommandStartTimeout(d time.Duration) ProxyCommandOption {
	return func(c *commandConfig) { c.startTimeout = d }
}

// inheritedEnv names the variables a program inherits, as Python's MCP
// SDK's DEFAULT_INHERITED_ENV_VARS does.
func inheritedEnv(goos string) []string {
	if goos == "windows" {
		return []string{
			"APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATH", "PATHEXT",
			"PROCESSOR_ARCHITECTURE", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE",
		}
	}
	return []string{"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER"}
}

// defaultCommandEnv returns the inherited variables that lookup finds, as
// "KEY=value". A value that starts with "()" is a shell function, which
// Python's MCP SDK leaves out because a shell would run it.
func defaultCommandEnv(lookup func(string) (string, bool)) []string {
	var env []string
	for _, name := range inheritedEnv(runtime.GOOS) {
		if value, ok := lookup(name); ok && !strings.HasPrefix(value, "()") {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// commandTerminateDuration is how long closing the program waits for it to
// exit after its input closes, and again after SIGTERM, as Python's MCP
// SDK waits.
const commandTerminateDuration = 2 * time.Second

// commandTransport starts cmd and lets the session kill it.
type commandTransport struct {
	cmd     *exec.Cmd
	session *backendSession
}

func (t commandTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	inner := &mcp.CommandTransport{Command: t.cmd, TerminateDuration: commandTerminateDuration}
	conn, err := inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	process := t.cmd.Process
	t.session.onKill(func() { _ = process.Kill() })
	return &commandConn{notifyingConn: notifyingConn{Connection: conn, session: t.session}}, nil
}

// commandConn cancels the backend's subscriptions/listen requests before
// it closes the program's input. A server may wait for its open requests
// after its input closes, as a fastmcp-go server waits for its
// ShutdownTimeout, and go-sdk sends the cancellation on a goroutine of
// its own, which can lose the race with the close.
type commandConn struct {
	notifyingConn
	mu      sync.Mutex
	listens []jsonrpc.ID
}

func (c *commandConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() && req.Method == "subscriptions/listen" {
		c.mu.Lock()
		c.listens = append(c.listens, req.ID)
		c.mu.Unlock()
	}
	return c.Connection.Write(ctx, msg)
}

func (c *commandConn) Close() error {
	c.mu.Lock()
	listens := c.listens
	c.mu.Unlock()
	for _, id := range listens {
		params, _ := json.Marshal(map[string]any{"requestId": id.Raw()})
		// A program that has exited cannot be written to, and closing
		// goes on regardless.
		_ = c.Connection.Write(context.Background(), &jsonrpc.Request{Method: "notifications/cancelled", Params: params})
	}
	return c.Connection.Close()
}
