package fastmcp_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleServer_HandleFunc() {
	s := fastmcp.New("bookings")
	s.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/health", nil))
	fmt.Println(rec.Code, rec.Body)
	// Output: 200 ok
}

func ExampleServer_Handle() {
	s := fastmcp.New("bookings")
	s.Handle("/webhooks/payments", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), method, "http://localhost:8000/webhooks/payments", nil))
		fmt.Println(method, rec.Code)
	}
	// Output:
	// POST 204
	// GET 405
}

func ExampleRouteOption() {
	s := fastmcp.New("bookings")
	opts := []fastmcp.RouteOption{fastmcp.PublicRoute()}
	s.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "up")
	}, opts...)
	fmt.Println("added")
	// Output: added
}

func ExamplePublicRoute() {
	s := fastmcp.New("bookings")
	// Pages on other origins may read the status page of a server bound to
	// a public address; a request that writes still gets every check.
	s.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "up")
	}, fastmcp.PublicRoute())

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/status", nil))
	fmt.Println(rec.Code, rec.Body)
	// Output: 200 up
}

func ExampleServer_Routes() {
	s := fastmcp.New("bookings")
	s.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})

	routes, err := s.Routes(fastmcp.MCPPath("/mcp"))
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler(fastmcp.MCPPath("/mcp")))
	mux.Handle("/", routes)
	web := httptest.NewServer(mux)
	defer web.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, web.URL+"/health", nil)
	if err != nil {
		panic(err)
	}
	resp, err := web.Client().Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(resp.StatusCode, string(body))
	// Output: 200 ok
}

func ExampleMaxRequestBodyBytes() {
	s := fastmcp.New("bookings")
	web := httptest.NewServer(s.Handler(fastmcp.MaxRequestBodyBytes(1024)))
	defer web.Close()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"padding":"` + strings.Repeat("x", 1024) + `"}}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, web.URL, strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := web.Client().Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	fmt.Println(resp.StatusCode)
	// Output: 413
}
