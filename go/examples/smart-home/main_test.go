package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestServer(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	for _, step := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"hue_set_light", map[string]any{"on": true}, "on"},
		{"fire_tv_launch_app", map[string]any{"app": "Music"}, "Music"},
		{"hue_read_lights", map[string]any{}, "on"},
		{"fire_tv_read_status", map[string]any{}, "Music"},
		{"fire_tv_press_home", map[string]any{}, "Home"},
	} {
		got, err := client.CallToolAs[string](t.Context(), c, step.tool, step.args)
		if err != nil || got != step.want {
			t.Fatalf("%s = %q, %v, want %q", step.tool, got, err, step.want)
		}
	}
}
