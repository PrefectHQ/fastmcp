package redis_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// The tests need a Redis server. FASTMCP_TEST_REDIS_URL names one, as
// the CI jobs that run on Linux alone do with a service container. Without
// it, TestMain starts a container with docker, as the Linux legs of the CI
// test matrix do. Without docker the tests skip, except in CI on Linux,
// where skipping would hide them, so there it fails the run. CI on macOS
// and Windows cannot run Linux containers, so there the tests skip.
const (
	urlEnv = "FASTMCP_TEST_REDIS_URL"
	// image is the one the CI service containers run, pinned to the same
	// digest.
	image = "redis:8-alpine@sha256:2bde1a2433be5f310d1be735ac9024348caee9e03de84e20f17bc324d8c04177"
)

var (
	// redisURL is the server the tests use, or empty when they skip.
	redisURL string
	// skipReason says why the tests skip.
	skipReason string
)

func TestMain(m *testing.M) {
	stop, err := findRedis()
	if err != nil {
		fmt.Fprintln(os.Stderr, "store/redis:", err)
		os.Exit(1)
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

// findRedis sets redisURL or skipReason, and returns a function that stops
// any container it started.
func findRedis() (stop func(), err error) {
	stop = func() {}
	redisURL = os.Getenv(urlEnv)
	inCI := os.Getenv("CI") != ""
	_, dockerErr := exec.LookPath("docker")
	switch {
	case redisURL != "":
		return stop, nil
	case inCI && runtime.GOOS != "linux":
		skipReason = "CI on " + runtime.GOOS + " cannot run a Redis container"
		return stop, nil
	case dockerErr == nil:
		return startContainer()
	case inCI:
		return stop, fmt.Errorf("CI on Linux needs %s or docker to run the Redis store tests", urlEnv)
	}
	skipReason = "set " + urlEnv + " or install docker to run the Redis store tests"
	fmt.Fprintln(os.Stderr, "store/redis: skipping the Redis tests:", skipReason)
	return stop, nil
}

// startContainer runs Redis in docker on a free port of the loopback
// interface, and waits until it answers.
func startContainer() (stop func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "run", "--detach", "--rm", "--publish", "127.0.0.1::6379", image).Output()
	if err != nil {
		return nil, fmt.Errorf("starting a Redis container: %w", err)
	}
	// G204: id is the container ID that docker run printed.
	id := strings.TrimSpace(string(out))
	stop = func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = exec.CommandContext(stopCtx, "docker", "stop", id).Run() //nolint:gosec // see above
	}
	out, err = exec.CommandContext(ctx, "docker", "port", id, "6379/tcp").Output() //nolint:gosec // see above
	if err != nil {
		stop()
		return nil, fmt.Errorf("reading the Redis container's port: %w", err)
	}
	addr := strings.Fields(string(out))[0]
	redisURL = "redis://" + addr + "/0"
	client := goredis.NewClient(&goredis.Options{Addr: addr})
	defer func() { _ = client.Close() }()
	// The port accepts connections before Redis does, so wait for a PING.
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for client.Ping(ctx).Err() != nil {
		select {
		case <-ctx.Done():
			stop()
			return nil, fmt.Errorf("waiting for the Redis container: %w", ctx.Err())
		case <-tick.C:
		}
	}
	return stop, nil
}

// client returns a client of the test Redis server, or skips the test when
// there is none.
func client(t *testing.T) *goredis.Client {
	t.Helper()
	if redisURL == "" {
		t.Skip(skipReason)
	}
	opts, err := goredis.ParseURL(redisURL)
	if err != nil {
		t.Fatal(err)
	}
	c := goredis.NewClient(opts)
	t.Cleanup(func() { _ = c.Close() })
	return c
}
