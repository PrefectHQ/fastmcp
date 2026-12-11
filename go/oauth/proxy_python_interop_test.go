//go:build interop

package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store/redis"
)

// proxyScript is Python FastMCP's OAuthProxy, configured as
// newProxyFixture configures the Go one.
const proxyScript = "testdata/proxy_python.py"

// TestPythonProxyVerifiesGoTokensForAPythonClient registers a client with
// the Python proxy, runs its authorization and code exchange through the
// Go proxy, and has the Python proxy verify the access token Go issued.
// The two share a Redis store, so Go reads Python's client record and
// Python reads Go's code, grant, and jti records.
func TestPythonProxyVerifiesGoTokensForAPythonClient(t *testing.T) {
	t.Parallel()
	f, python := newSharedProxies(t)
	var registered struct {
		ClientID string `json:"client_id"`
	}
	python.run("register", nil, &registered)

	tokens := f.exchange(registered.ClientID, f.code(registered.ClientID))
	if tokens.AccessToken == "" {
		t.Fatalf("Go refused the Python client's code exchange: %s", tokens.raw)
	}

	var verified *struct {
		Subject  string `json:"subject"`
		ClientID string `json:"client_id"`
	}
	python.run("verify", map[string]string{"token": tokens.AccessToken}, &verified)
	if verified == nil || verified.Subject != "alice" || verified.ClientID != "upstream-client" {
		t.Errorf("Python verified Go's access token as %+v, want subject alice for upstream-client", verified)
	}
}

// TestPythonProxyRefreshesAGoGrant has the Python proxy redeem a refresh
// token the Go proxy issued, then has the Go proxy verify the access token
// and redeem the refresh token Python issued, so each reads the refresh,
// rotation, grant, and jti records the other wrote.
func TestPythonProxyRefreshesAGoGrant(t *testing.T) {
	t.Parallel()
	f, python := newSharedProxies(t)
	clientID, tokens := f.login()

	var refreshed proxyTokens
	python.run("refresh", map[string]string{"client_id": clientID, "token": tokens.RefreshToken}, &refreshed)

	if got := f.verify(refreshed.AccessToken); got != "alice" {
		t.Errorf("Go verified Python's access token as %q, want alice", got)
	}
	if again := f.refresh(clientID, refreshed.RefreshToken); again.AccessToken == "" {
		t.Errorf("Go refused Python's refresh token: %s", again.raw)
	}
}

// newSharedProxies returns a Go proxy fixture that keeps its records in
// the test Redis server, and the Python proxy for the same identity
// provider and server.
func newSharedProxies(t *testing.T) (*proxyFixture, pythonProxy) {
	t.Helper()
	url, c := testRedis(t)
	// Every key the proxies write is random, a client ID, a jti, or a
	// token hash, so tests sharing the server, and runs sharing it, do not
	// collide. The collections cannot take a prefix, since they must be
	// the ones Python reads.
	f := newProxyFixture(t, func(opts *oauth.ProxyOptions) {
		opts.Store = redis.New(c)
		// Python checks the times in Go's records against its own clock,
		// and Go against its own the times in Python's, so both run on the
		// real one.
		opts.Now = time.Now
	})
	return f, pythonProxy{t: t, spec: map[string]string{
		"redis_url":      url,
		"authorize_url":  f.idp.AuthorizeURL(),
		"token_url":      f.idp.TokenURL(),
		"revocation_url": f.idp.RevocationURL(),
		"issuer":         f.idp.URL,
		"public_key":     f.idp.PublicKeyPEM(),
	}}
}

// pythonProxy runs proxyScript's commands with spec.
type pythonProxy struct {
	t    *testing.T
	spec map[string]string
}

// run runs command with the spec and args, and decodes what it prints
// into out.
func (p pythonProxy) run(command string, args map[string]string, out any) {
	p.t.Helper()
	spec := maps.Clone(p.spec)
	maps.Copy(spec, args)
	spec["command"] = command
	input, err := json.Marshal(spec)
	if err != nil {
		p.t.Fatal(err)
	}
	// The first uv run downloads Python FastMCP.
	ctx, cancel := context.WithTimeout(p.t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "uv", "run", "--quiet", "--script", proxyScript)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = p.t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		p.t.Fatalf("Python %s: %v", command, err)
	}
	if err := json.Unmarshal(stdout, out); err != nil {
		p.t.Fatalf("Python %s: %v in %q", command, err, stdout)
	}
}

// The Redis server the Python tests share, found as store/redis's tests
// find theirs: the one FASTMCP_TEST_REDIS_URL names, as in CI's interop
// job, or else a container started with docker. Without either the tests
// skip, except in CI on Linux, where skipping would hide them.
const (
	redisURLEnv = "FASTMCP_TEST_REDIS_URL"
	// redisImage is the one the CI service containers run, pinned to the
	// same digest.
	redisImage = "redis:8-alpine@sha256:2bde1a2433be5f310d1be735ac9024348caee9e03de84e20f17bc324d8c04177"
)

// sharedRedis starts the container at most once, on the first test that
// asks, so a run of only the other interop tests needs no docker.
var sharedRedis struct {
	once sync.Once
	url  string
	skip string
	err  error
	stop func()
}

func TestMain(m *testing.M) {
	code := m.Run()
	if sharedRedis.stop != nil {
		sharedRedis.stop()
	}
	os.Exit(code)
}

// testRedis returns the test Redis server's URL and a client of it, or
// skips the test when there is none.
func testRedis(t *testing.T) (string, *goredis.Client) {
	t.Helper()
	sharedRedis.once.Do(func() {
		sharedRedis.url, sharedRedis.skip, sharedRedis.stop, sharedRedis.err = findRedis()
	})
	switch {
	case sharedRedis.err != nil:
		t.Fatal(sharedRedis.err)
	case sharedRedis.url == "":
		t.Skip(sharedRedis.skip)
	}
	opts, err := goredis.ParseURL(sharedRedis.url)
	if err != nil {
		t.Fatal(err)
	}
	c := goredis.NewClient(opts)
	t.Cleanup(func() { _ = c.Close() })
	return sharedRedis.url, c
}

// findRedis returns the URL of a Redis server, or why there is none, and
// a function that stops any container it started.
func findRedis() (url, skip string, stop func(), err error) {
	if url = os.Getenv(redisURLEnv); url != "" {
		return url, "", nil, nil
	}
	inCI := os.Getenv("CI") != ""
	_, dockerErr := exec.LookPath("docker")
	switch {
	case inCI && runtime.GOOS != "linux":
		return "", "CI on " + runtime.GOOS + " cannot run a Redis container", nil, nil
	case dockerErr == nil:
		url, stop, err = startRedisContainer()
		return url, "", stop, err
	case inCI:
		return "", "", nil, fmt.Errorf("CI on Linux needs %s or docker to run the Python proxy tests", redisURLEnv)
	}
	return "", "set " + redisURLEnv + " or install docker to run the Python proxy tests", nil, nil
}

// startRedisContainer runs Redis in docker on a free port of the loopback
// interface, and waits until it answers.
func startRedisContainer() (url string, stop func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "run", "--detach", "--rm", "--publish", "127.0.0.1::6379", redisImage).Output()
	if err != nil {
		return "", nil, fmt.Errorf("starting a Redis container: %w", err)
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
		return "", nil, fmt.Errorf("reading the Redis container's port: %w", err)
	}
	addr := strings.Fields(string(out))[0]
	client := goredis.NewClient(&goredis.Options{Addr: addr})
	defer func() { _ = client.Close() }()
	// The port accepts connections before Redis does, so wait for a PING.
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for client.Ping(ctx).Err() != nil {
		select {
		case <-ctx.Done():
			stop()
			return "", nil, fmt.Errorf("waiting for the Redis container: %w", ctx.Err())
		case <-tick.C:
		}
	}
	return "redis://" + addr + "/0", stop, nil
}
