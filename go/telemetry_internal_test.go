package fastmcp

import (
	"context"
	"net/http"
	"testing"
)

func TestHTTPVersionNamesHTTP2WithoutAMinorVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		major, minor int
		want         string
	}{
		{1, 0, "1.0"},
		{1, 1, "1.1"},
		{2, 0, "2"},
		{3, 0, "3"},
	}
	for _, tt := range tests {
		ctx := withHTTPVersion(context.Background(), &http.Request{ProtoMajor: tt.major, ProtoMinor: tt.minor})
		if got := HTTPVersion(ctx); got != tt.want {
			t.Errorf("HTTP/%d.%d: HTTPVersion = %q, want %q", tt.major, tt.minor, got, tt.want)
		}
	}
}
