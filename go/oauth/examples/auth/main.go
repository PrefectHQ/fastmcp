// Command auth inspects a provider's challenge and metadata without logging in.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

const root = "http://127.0.0.1:8000"

type message struct {
	Message string `json:"message"`
}

func newServer(name string, auth fastmcp.AuthProvider) *fastmcp.Server {
	s := fastmcp.New(name, fastmcp.WithAuth(auth))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in message) (string, error) {
		return "[" + name + "] " + in.Message, nil
	})
	return s
}

func mounted(mux *http.ServeMux) (map[string]*fastmcp.Server, error) {
	github, err := providers.NewGitHub(providers.GitHubOptions{Proxy: proxy(root + "/api/mcp/github")})
	if err != nil {
		return nil, err
	}
	google, err := providers.NewGoogle(providers.GoogleOptions{Proxy: proxy(root + "/api/mcp/google")})
	if err != nil {
		return nil, err
	}
	servers := make(map[string]*fastmcp.Server)
	for _, app := range []struct {
		name     string
		provider *oauth.Proxy
	}{{"github", github}, {"google", google}} {
		prefix := "/api/mcp/" + app.name
		s := newServer(app.name, app.provider)
		servers[prefix] = s
		mux.Handle(prefix+"/mcp", s.Handler())
		mux.Handle(prefix+"/", http.StripPrefix(prefix, fastmcp.AuthRoutes(app.provider, "/mcp")))
		// Each issuer has a distinct discovery URL at the host root.
		for _, route := range app.provider.WellKnownRoutes("/mcp") {
			if strings.HasSuffix(route.Path, prefix) || strings.HasSuffix(route.Path, prefix+"/mcp") {
				mux.Handle(route.Path, route.Handler)
			}
		}
	}
	return servers, nil
}

func run(ctx context.Context, name string) ([]string, error) {
	mux := http.NewServeMux()
	if name == "mounted" {
		servers, err := mounted(mux)
		if err != nil {
			return nil, err
		}
		var urls []string
		for _, vendor := range []string{"github", "google"} {
			prefix := "/api/mcp/" + vendor
			doc, err := metadata(ctx, mux, "/.well-known/oauth-authorization-server"+prefix)
			if err != nil {
				return nil, err
			}
			if doc["issuer"] != root+prefix {
				return nil, fmt.Errorf("unexpected issuer %v", doc["issuer"])
			}
			resource, err := inspect(ctx, mux, servers[prefix], vendor, prefix)
			if err != nil {
				return nil, err
			}
			urls = append(urls, resource)
		}
		return urls, nil
	}
	auth, err := provider(ctx, name)
	if err != nil {
		return nil, err
	}
	s := newServer(name, auth)
	mux.Handle("/mcp", s.Handler())
	mux.Handle("/", fastmcp.AuthRoutes(auth, "/mcp"))
	resource, err := inspect(ctx, mux, s, name, "")
	if err != nil {
		return nil, err
	}
	return []string{resource}, nil
}

func metadata(ctx context.Context, h http.Handler, path string) (map[string]any, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, root+path, nil))
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("GET %s returned %d", path, w.Code)
	}
	var doc map[string]any
	err := json.Unmarshal(w.Body.Bytes(), &doc)
	return doc, err
}

func inspect(ctx context.Context, h http.Handler, s *fastmcp.Server, name, prefix string) (string, error) {
	path := prefix + "/mcp"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, root+path, nil))
	challenge := w.Header().Get("WWW-Authenticate")
	discovery := "/.well-known/oauth-protected-resource" + path
	if w.Code != http.StatusUnauthorized || !strings.Contains(challenge, root+discovery) {
		return "", fmt.Errorf("unexpected challenge %d %q", w.Code, challenge)
	}
	doc, err := metadata(ctx, h, discovery)
	if err != nil {
		return "", err
	}
	if doc["resource"] != root+path {
		return "", fmt.Errorf("unexpected resource %v", doc["resource"])
	}

	// The in-memory transport exercises the tool separately from HTTP auth.
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		return "", err
	}
	reply, callErr := client.CallToolAs[string](ctx, c, "echo", message{"hello"})
	if err := errors.Join(callErr, c.Close()); err != nil {
		return "", err
	}
	if reply != "["+name+"] hello" {
		return "", fmt.Errorf("unexpected echo %q", reply)
	}
	fmt.Println(reply, challenge, doc["authorization_servers"])
	return root + path, nil
}

func main() {
	name := "github_oauth"
	if len(os.Args) > 1 {
		name = os.Args[1]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	_, err := run(ctx, name)
	cancel()
	if err != nil {
		log.Fatal(err)
	}
}
