package ssrf_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
)

func ExampleIsAllowed() {
	for _, s := range []string{
		"8.8.8.8",          // public
		"10.0.0.1",         // private
		"169.254.169.254",  // link-local: cloud metadata services
		"100.64.0.1",       // shared address space
		"::ffff:127.0.0.1", // IPv4-mapped loopback
		"64:ff9b::a00:1",   // NAT64 of 10.0.0.1
	} {
		fmt.Println(s, ssrf.IsAllowed(netip.MustParseAddr(s)))
	}
	// Output:
	// 8.8.8.8 true
	// 10.0.0.1 false
	// 169.254.169.254 false
	// 100.64.0.1 false
	// ::ffff:127.0.0.1 false
	// 64:ff9b::a00:1 false
}

func ExampleFetcher() {
	// A client ID metadata document URL must have a path, and the
	// document is small.
	f := &ssrf.Fetcher{MaxSize: 5 << 10, RequirePath: true}
	_, err := f.Fetch(context.Background(), "https://client.example.com/")
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL))
	fmt.Println(err)
	// Output:
	// true
	// URL must have a non-root path
}

func ExampleFetcher_Fetch() {
	var f ssrf.Fetcher
	_, err := f.Fetch(context.Background(), "http://169.254.169.254/latest/meta-data/")
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL))
	fmt.Println(err)
	// Output:
	// true
	// URL must use HTTPS, got: http
}

func ExampleFetcher_FetchResponse() {
	var f ssrf.Fetcher
	// Revalidate a cached document: a 304 is a success too.
	header := http.Header{"If-None-Match": {`"v1"`}}
	_, err := f.FetchResponse(context.Background(), "http://client.example.com/metadata.json",
		header, http.StatusOK, http.StatusNotModified)
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL))
	fmt.Println(err)
	// Output:
	// true
	// URL must use HTTPS, got: http
}

func ExampleFetcher_admit() {
	// Allow one connection at a time to each address, counting the
	// addresses the fetches dial.
	var mu sync.Mutex
	open := map[netip.Addr]int{}
	f := &ssrf.Fetcher{Admit: func(addr netip.Addr) (func(), error) {
		mu.Lock()
		defer mu.Unlock()
		if open[addr] >= 1 {
			return nil, errors.New("one connection at a time")
		}
		open[addr]++
		return func() {
			mu.Lock()
			defer mu.Unlock()
			open[addr]--
		}, nil
	}}
	// Another fetch holds the connection to 1.1.1.1, so this one ends
	// before it dials.
	open[netip.MustParseAddr("1.1.1.1")] = 1
	_, err := f.Fetch(context.Background(), "https://1.1.1.1/jwks.json")
	fmt.Println(errors.Is(err, ssrf.ErrFetch))
	fmt.Println(err)
	// Output:
	// true
	// Connection to 1.1.1.1:443 not admitted: one connection at a time
}

func ExampleErrUnsafeURL() {
	var f ssrf.Fetcher
	_, err := f.Fetch(context.Background(), "https://example.com:0/jwks.json")
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL), errors.Is(err, ssrf.ErrFetch))
	fmt.Println(err)
	// Output:
	// true false
	// Invalid URL: port 0 is not valid
}

func ExampleErrFetch() {
	// The overall timeout has passed before the first connection, so the
	// fetch ends without touching the network.
	f := &ssrf.Fetcher{OverallTimeout: time.Nanosecond}
	_, err := f.Fetch(context.Background(), "https://1.1.1.1/jwks.json")
	fmt.Println(errors.Is(err, ssrf.ErrUnsafeURL), errors.Is(err, ssrf.ErrFetch))
	fmt.Println(err)
	// Output:
	// false true
	// Overall timeout exceeded: https://1.1.1.1/jwks.json
}

func ExampleResponse() {
	// freshness reports what a conditional fetch's response means for a
	// cached copy.
	freshness := func(resp *ssrf.Response) string {
		if resp.StatusCode == http.StatusNotModified {
			return "cached copy is current"
		}
		return fmt.Sprintf("replace cached copy with %d bytes, ETag %s", len(resp.Body), resp.Header.Get("ETag"))
	}
	fmt.Println(freshness(&ssrf.Response{StatusCode: http.StatusNotModified}))
	fmt.Println(freshness(&ssrf.Response{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"keys":[]}`),
		Header:     http.Header{"Etag": {`"v2"`}},
	}))
	// Output:
	// cached copy is current
	// replace cached copy with 11 bytes, ETag "v2"
}
