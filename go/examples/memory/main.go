// Command memory ranks observations by cosine similarity over word counts.
package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type observations struct {
	Contents []string `json:"contents"`
}
type search struct {
	Query string `json:"query"`
}

type vector map[string]float64

type note struct {
	text   string
	counts vector
}

func words(text string) vector {
	counts := make(vector)
	for _, word := range strings.Fields(strings.ToLower(text)) {
		counts[word]++
	}
	return counts
}

func dot(a, b vector) float64 {
	var total float64
	for word, count := range a {
		total += count * b[word]
	}
	return total
}

func cosine(a, b vector) float64 {
	norm := math.Sqrt(dot(a, a) * dot(b, b))
	if norm == 0 {
		return 0
	}
	return dot(a, b) / norm
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Memory")
	var mu sync.RWMutex
	var notes []note
	fastmcp.AddTool(s, "remember", func(_ context.Context, in observations) (string, error) {
		batch := make([]note, len(in.Contents))
		for i, text := range in.Contents {
			batch[i] = note{text, words(text)}
		}
		mu.Lock()
		defer mu.Unlock()
		notes = append(notes, batch...)
		return fmt.Sprintf("Saved %d observations", len(in.Contents)), nil
	})
	fastmcp.AddTool(s, "nearest", func(_ context.Context, in search) (string, error) {
		mu.RLock()
		defer mu.RUnlock()
		query := words(in.Query)
		best, match := 0.0, "No match"
		for _, item := range notes {
			if score := cosine(query, item.counts); score > best {
				best, match = score, item.text
			}
		}
		return match, nil
	}, fastmcp.ReadOnly())
	fastmcp.AddTool(s, "read_profile", func(context.Context, struct{}) (string, error) {
		mu.RLock()
		defer mu.RUnlock()
		texts := make([]string, len(notes))
		for i, item := range notes {
			texts[i] = item.text
		}
		return strings.Join(texts, "\n"), nil
	}, fastmcp.ReadOnly())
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
