package openapi_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/openapi"
)

func TestCompressedUpstreamJSONReachesTheClient(t *testing.T) {
	t.Parallel()
	const body = `{"name":"Rex"}`
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	if _, err := zw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	peer, socket := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	t.Cleanup(func() { _ = socket.Close() })
	if err := peer.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer func() { _ = peer.Close() }()
		_, err := http.ReadRequest(bufio.NewReader(peer))
		if err == nil {
			_, _ = fmt.Fprintf(peer, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n", compressed.Len())
			_, _ = peer.Write(compressed.Bytes())
		}
	}()
	upstream := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return socket, nil }}
	t.Cleanup(upstream.CloseIdleConnections)
	s := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: upstream}))
	handler := s.Handler()
	mcpHTTP := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result(), nil
	})
	c, err := client.Connect(t.Context(), client.HTTP("http://localhost/mcp", client.WithHTTPClient(&http.Client{Transport: mcpHTTP}), client.WithHeader("Accept-Encoding", "gzip")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	text, failed := callText(t, c, "get_pet", map[string]string{"id": "7"})
	if failed || text != body {
		t.Fatalf("tool returned %q, failed %t, want %s", text, failed, body)
	}
}

func TestDeclaredGzipHeaderReturnsJSON(t *testing.T) {
	t.Parallel()
	const body = `{"name":"Rex"}`
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	if _, err := writer.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Accept-Encoding") == "gzip" {
			resp := jsonResponse(req, 200, encoded.String())
			resp.Header.Set("Content-Encoding", "gzip")
			return resp, nil
		}
		return jsonResponse(req, 200, body), nil
	})
	doc := strings.Replace(petsDoc, `"parameters": [`, `"parameters": [{"name":"Accept-Encoding","in":"header","schema":{"type":"string"}},`, 1)
	s, err := openapi.New("pets", []byte(doc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: upstream}))
	if err != nil {
		t.Fatal(err)
	}
	text, failed := callText(t, fastmcptest.Connect(t, s), "get_pet", map[string]string{"id": "7", "Accept-Encoding": "gzip"})
	if failed || text != body {
		t.Fatalf("tool returned %q, failed %t, want %s", text, failed, body)
	}
}

func TestClientAlreadyDecompressedResponse(t *testing.T) {
	t.Parallel()
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := jsonResponse(req, 200, `{"name":"Rex"}`)
		resp.Header.Set("Content-Encoding", "gzip")
		resp.Uncompressed = true
		return resp, nil
	})
	s := petsServer(t, "http://pets.test", openapi.WithHTTPClient(&http.Client{Transport: upstream}))
	text, failed := callText(t, fastmcptest.Connect(t, s), "get_pet", map[string]string{"id": "7"})
	if failed || text != `{"name":"Rex"}` {
		t.Fatalf("tool returned %q, failed %t", text, failed)
	}
}

func TestDeclaredGzipHeaderRejectsCorruptResponse(t *testing.T) {
	t.Parallel()
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := jsonResponse(req, 200, "not gzip")
		resp.Header.Set("Content-Encoding", "gzip")
		return resp, nil
	})
	doc := strings.Replace(petsDoc, `"parameters": [`, `"parameters": [{"name":"Accept-Encoding","in":"header","schema":{"type":"string"}},`, 1)
	s, err := openapi.New("pets", []byte(doc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: upstream}))
	if err != nil {
		t.Fatal(err)
	}
	_, failed := callText(t, fastmcptest.Connect(t, s), "get_pet", map[string]string{"id": "7", "Accept-Encoding": "gzip"})
	if !failed {
		t.Fatal("accepted a corrupt gzip response")
	}
}

func TestDeclaredGzipHeaderBoundsExpandedResponse(t *testing.T) {
	t.Parallel()
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	if _, err := writer.Write(bytes.Repeat([]byte("a"), 1024)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := jsonResponse(req, 200, encoded.String())
		resp.Header.Set("Content-Encoding", "gzip")
		return resp, nil
	})
	doc := strings.Replace(petsDoc, `"parameters": [`, `"parameters": [{"name":"Accept-Encoding","in":"header","schema":{"type":"string"}},`, 1)
	s, err := openapi.New("pets", []byte(doc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: upstream}), openapi.WithMaxResponseSize(64))
	if err != nil {
		t.Fatal(err)
	}
	message, failed := callText(t, fastmcptest.Connect(t, s), "get_pet", map[string]string{"id": "7", "Accept-Encoding": "gzip"})
	if !failed || !strings.Contains(message, "larger than 64 bytes") {
		t.Fatalf("tool returned %q, failed %t", message, failed)
	}
}

func TestDeclaredGzipHeaderRejectsTruncatedResponse(t *testing.T) {
	t.Parallel()
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	if _, err := writer.Write([]byte(`{"name":"Rex"}`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := jsonResponse(req, 200, string(encoded.Bytes()[:encoded.Len()-4]))
		resp.Header.Set("Content-Encoding", "gzip")
		return resp, nil
	})
	doc := strings.Replace(petsDoc, `"parameters": [`, `"parameters": [{"name":"Accept-Encoding","in":"header","schema":{"type":"string"}},`, 1)
	s, err := openapi.New("pets", []byte(doc), openapi.WithServerURL(), openapi.WithHTTPClient(&http.Client{Transport: upstream}))
	if err != nil {
		t.Fatal(err)
	}
	_, failed := callText(t, fastmcptest.Connect(t, s), "get_pet", map[string]string{"id": "7", "Accept-Encoding": "gzip"})
	if !failed {
		t.Fatal("accepted a truncated gzip response")
	}
}
