package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleServer_Run() {
	// A program passes a context from signal.NotifyContext, and calls Run
	// with no options to serve stdio, or HTTP when FASTMCP_TRANSPORT=http.
	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() { done <- fastmcp.New("notes").Run(ctx, fastmcp.WithListener(ln)) }()

	c, err := client.Connect(ctx, client.HTTP("http://"+ln.Addr().String()+"/mcp"))
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}

func ExampleRunOption() {
	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	opts := []fastmcp.RunOption{fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(30 * time.Second)}
	done := make(chan error, 1)
	go func() { done <- fastmcp.New("notes").Run(ctx, opts...) }()

	c, err := client.Connect(ctx, client.HTTP("http://"+ln.Addr().String()+"/mcp"))
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}

func ExampleHTTP() {
	// Port 0 picks a free port, and Run logs the URL it serves.
	logs, logWriter := io.Pipe()
	s := fastmcp.New("notes", fastmcp.WithLogger(slog.New(slog.NewJSONHandler(logWriter, nil))))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, fastmcp.HTTP("127.0.0.1:0")) }()

	var line struct {
		URL string `json:"url"`
	}
	decoder := json.NewDecoder(logs)
	for line.URL == "" {
		if err := decoder.Decode(&line); err != nil {
			panic(err)
		}
	}
	go func() { _, _ = io.Copy(io.Discard, logs) }()

	c, err := client.Connect(ctx, client.HTTP(line.URL))
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}

func ExampleWithIO() {
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx := context.Background()
	done := make(chan error, 1)
	go func() { done <- fastmcp.New("notes").Run(ctx, fastmcp.WithIO(serverIn, serverOut)) }()

	c, err := client.Connect(ctx, &mcp.IOTransport{Reader: clientIn, Writer: clientOut})
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}

func ExampleWithListener() {
	env := map[string]string{"FASTMCP_STREAMABLE_HTTP_PATH": "/notes/mcp"}
	s := fastmcp.New("notes", fastmcp.WithEnv(func(key string) string { return env[key] }))

	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, fastmcp.WithListener(ln)) }()

	c, err := client.Connect(ctx, client.HTTP("http://"+ln.Addr().String()+"/notes/mcp"))
	if err != nil {
		panic(err)
	}
	fmt.Println(c.ServerInfo().Name)
	_ = c.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}

func ExampleShutdownTimeout() {
	started := make(chan struct{})
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "export_notes", func(ctx context.Context, _ struct{}) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})

	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(10*time.Millisecond)) }()

	c, err := client.Connect(ctx, client.HTTP("http://"+ln.Addr().String()+"/mcp"))
	if err != nil {
		panic(err)
	}
	go func() { _, _ = c.CallTool(context.Background(), "export_notes", nil) }()
	<-started

	stop()
	err = <-done
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	_ = c.Close()
	// Output: true
}

func ExampleWithHandlerOptions() {
	s := fastmcp.New("notes")
	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, fastmcp.WithListener(ln),
			fastmcp.WithHandlerOptions(fastmcp.AllowedOrigins("https://app.example.com")))
	}()

	fmt.Println(originStatus("http://"+ln.Addr().String()+"/mcp", "https://app.example.com"))
	stop()
	fmt.Println(<-done)
	// Output:
	// allowed
	// <nil>
}
