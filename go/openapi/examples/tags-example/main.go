// Command tags-example routes tagged OpenAPI operations to tools and resources.
package main

import (
	"context"
	_ "embed"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

var strategy = flag.String("strategy", "admin", "Route by admin, exclude, pattern or all")

//go:embed routes.json
var spec []byte

// sampleAPI serves local responses without a network dependency.
type sampleAPI struct{}

func (sampleAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	body := map[string]string{
		"GET /users":       `[{"id":1,"name":"Alice"},{"id":2,"name":"Bob"}]`,
		"POST /users":      `{"id":3,"name":"Chris"}`,
		"GET /admin/stats": `{"total_users":100,"active_sessions":25}`,
		"GET /health":      `{"status":"healthy"}`,
		"GET /metrics":     `{"requests":1000,"errors":5}`,
	}[req.Method+" "+req.URL.Path]
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func newServer() *fastmcp.Server {
	return routed(*strategy)
}

func routed(name string) *fastmcp.Server {
	get := openapi.RouteMap{Methods: []string{http.MethodGet}, Type: openapi.Resource}
	var routes []openapi.RouteMap
	switch name {
	case "admin":
		routes = []openapi.RouteMap{{Tags: []string{"admin"}, Type: openapi.Tool}, get}
	case "exclude":
		routes = []openapi.RouteMap{{Tags: []string{"internal"}, Type: openapi.Exclude}, get}
	case "pattern":
		routes = []openapi.RouteMap{{Pattern: regexp.MustCompile("^/admin/"), Tags: []string{"admin"}, Type: openapi.Tool}, {Tags: []string{"public"}, Type: openapi.Tool}, get}
	case "all":
		routes = []openapi.RouteMap{{Tags: []string{"users", "admin"}, Type: openapi.Tool}, get}
	default:
		log.Fatal("choose admin, exclude, pattern or all")
	}
	s, err := openapi.New("Tagged API", spec, openapi.WithBaseURL("https://sample.example"), openapi.WithHTTPClient(&http.Client{Transport: sampleAPI{}}), openapi.WithRouteMaps(routes...))
	if err != nil {
		log.Fatal(err)
	}
	return s
}

func main() {
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
