package main

import (
	"errors"
	"testing"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestConvertLength(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args ConvertArgs
		want Length
	}{
		{"miles to kilometres", ConvertArgs{Value: 1, From: "mi", To: "km"}, Length{Value: 1.609344, Unit: "km"}},
		{"feet to inches", ConvertArgs{Value: 2, From: "ft", To: "in"}, Length{Value: 24, Unit: "in"}},
		{"same unit", ConvertArgs{Value: 5, From: "m", To: "m"}, Length{Value: 5, Unit: "m"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			conn := fastmcptest.Connect(t, newServer())

			got, err := client.CallToolAs[Length](t.Context(), conn, "convert_length", c.args)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestConvertLengthRefusesAnUnknownUnit(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.CallTool(t.Context(), "convert_length", map[string]any{"value": 1, "from": "furlong", "to": "m"})

	if toolErr := (*client.ToolCallError)(nil); !errors.As(err, &toolErr) {
		t.Fatalf("got %v, want a tool error", err)
	}
}

func TestConvertLengthOverEveryTransport(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, newServer())

			got, err := client.CallToolAs[Length](t.Context(), c, "convert_length", ConvertArgs{Value: 1000, From: "m", To: "km"})
			if err != nil || got != (Length{Value: 1, Unit: "km"}) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
