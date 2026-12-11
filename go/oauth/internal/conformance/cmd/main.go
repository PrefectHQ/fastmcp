// Command conformance runs the MCP conformance suite's authorization
// server scenarios against an in-memory oauth.Provider. `make
// conformance-authorization` runs it with the suite's npm package:
//
//	conformance @modelcontextprotocol/conformance@<version>
//
// The suite prints an authorization URL for a person to open in a browser.
// The provider issues a code without a login page, so this command follows
// the URL itself, and the redirect delivers the code to the suite.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// runTimeout bounds the whole run. The suite waits up to five minutes for
// the authorization callback, so a run that has not finished by then never
// will.
const runTimeout = 6 * time.Minute

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: conformance <conformance suite npm package>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	err := run(ctx, os.Args[1])
	cancel()
	if err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, suite string) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	base := "http://" + ln.Addr().String()
	provider, err := oauth.NewInMemoryProvider(oauth.Options{
		BaseURL:            base,
		ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true},
		Revocation:         true,
	})
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	for _, r := range provider.Routes("/mcp") {
		mux.Handle(r.Path, r.Handler)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(ln) }()
	defer func() { _ = server.Close() }()

	callbackPort, err := freePort(ctx)
	if err != nil {
		return err
	}
	clientID, err := register(ctx, base, callbackPort)
	if err != nil {
		return err
	}

	// The issuer is normalized with a trailing slash, as Python FastMCP's
	// is, and the suite compares it with --url as given. With no
	// --scenario the suite runs both authorization server scenarios in one
	// run; authorization-code-grant reads the metadata the first one
	// fetched.
	// G204: the package comes from the Makefile, and every other argument
	// is a URL, ID, or port this command made.
	cmd := exec.CommandContext(ctx, "npx", "--yes", suite, "authorization", //nolint:gosec // see above
		"--url", base+"/",
		"--client-id", clientID,
		"--port", strconv.Itoa(callbackPort),
		"--resource", base+"/mcp")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	followAuthorizationURL(ctx, bufio.NewReader(stdout))
	return cmd.Wait()
}

// freePort returns a port no listener holds now, for the suite's callback
// server. The suite takes the port as a number, so it cannot listen on
// port 0 and report what it got.
func freePort(ctx context.Context) (int, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port //nolint:errcheck,forcetypeassert // a TCP listener has a TCP address
	return port, ln.Close()
}

// register registers a public client whose redirect URI is the suite's
// callback, through the provider's registration endpoint.
func register(ctx context.Context, base string, callbackPort int) (string, error) {
	body := fmt.Sprintf(`{"redirect_uris": ["http://127.0.0.1:%d/callback"], "token_endpoint_auth_method": "none"}`, callbackPort)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/register", strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var client struct {
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&client); err != nil || client.ClientID == "" {
		return "", errors.Join(fmt.Errorf("registering a client: %s", resp.Status), err)
	}
	return client.ClientID, nil
}

var authorizationURL = regexp.MustCompile(`https?://\S+/authorize\?\S+`)

// followAuthorizationURL copies the suite's output to standard output and
// opens the authorization URL it prints, as a browser would. The suite
// starts its callback server after it prints the URL, so the URL is opened
// once the suite reports that server started.
func followAuthorizationURL(ctx context.Context, suiteOutput *bufio.Reader) {
	pending := ""
	for {
		line, err := suiteOutput.ReadString('\n')
		fmt.Print(line)
		if found := authorizationURL.FindString(line); found != "" {
			pending = found
		}
		if pending != "" && strings.HasPrefix(line, "Callback server started") {
			go open(ctx, pending)
			pending = ""
		}
		if err != nil {
			return
		}
	}
}

func open(ctx context.Context, url string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		log.Print(err)
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("opening the authorization URL: %v", err)
		return
	}
	_ = resp.Body.Close()
}
