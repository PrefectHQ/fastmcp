package main

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestMountedTool(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[string](t.Context(), c, "weather_get_weather_forecast", forecastArgs{Location: "Paris"})
	if err != nil || got != "Sunny skies for Paris today!" {
		t.Fatalf("got %v, %v", got, err)
	}
}
