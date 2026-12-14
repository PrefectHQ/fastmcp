// Command screenshot returns and analyzes a synthetic screen image.
package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"log"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type (
	swatch struct {
		Count int      `json:"count"`
		RGB   [3]uint8 `json:"rgb"`
	}
	palette struct {
		TopColors   []swatch `json:"top_colors"`
		TotalPixels int      `json:"total_pixels"`
	}
)

func sampleScreen() *image.RGBA {
	screen := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := range 100 {
		for x := range 100 {
			pixel := color.RGBA{R: 25, G: 56, B: 100, A: 255}
			if y < 25 {
				pixel = color.RGBA{R: 230, G: 240, B: 250, A: 255}
			}
			screen.SetRGBA(x, y, pixel)
		}
	}
	return screen
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Screenshot Demo")
	screen := sampleScreen()
	fastmcp.AddTool(s, "take_screenshot", func(context.Context, struct{}) (*mcp.ImageContent, error) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, screen); err != nil {
			return nil, err
		}
		return fastmcp.Image(buf.Bytes(), "image/png"), nil
	})
	fastmcp.AddTool(s, "analyze_colors", func(context.Context, struct{}) (palette, error) {
		counts := map[color.RGBA]int{}
		for y := range screen.Bounds().Dy() {
			for x := range screen.Bounds().Dx() {
				counts[screen.RGBAAt(x, y)]++
			}
		}
		result := palette{TotalPixels: screen.Bounds().Dx() * screen.Bounds().Dy()}
		for rgb, count := range counts {
			result.TopColors = append(result.TopColors, swatch{Count: count, RGB: [3]uint8{rgb.R, rgb.G, rgb.B}})
		}
		slices.SortFunc(result.TopColors, func(a, b swatch) int { return b.Count - a.Count })
		result.TopColors = result.TopColors[:min(10, len(result.TopColors))]
		return result, nil
	})
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
