package fastmcp

import (
	"runtime/debug"
	"testing"
)

func TestSDKVersion(t *testing.T) {
	t.Parallel()
	withSDK := &debug.BuildInfo{Deps: []*debug.Module{{Path: "example.test/other", Version: "v9.9.9"}, {Path: sdkModule, Version: "v1.9.1"}}}
	withoutSDK := &debug.BuildInfo{Deps: []*debug.Module{{Path: "example.test/other", Version: "v9.9.9"}}}
	tests := []struct {
		name string
		info *debug.BuildInfo
		ok   bool
		want string
	}{
		{"listed", withSDK, true, "1.9.1"},
		{"missing from the build info", withoutSDK, true, "unknown"},
		{"no build info", nil, false, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sdkVersion(tt.info, tt.ok); got != tt.want {
				t.Errorf("sdkVersion = %q, want %q", got, tt.want)
			}
		})
	}
}
