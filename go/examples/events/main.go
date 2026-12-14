// Command events replays one Jetstream post from cursor 0.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/events"
)

type (
	commit struct {
		URI        string            `json:"uri"`
		DID        string            `json:"did"`
		Collection string            `json:"collection"`
		Operation  string            `json:"operation"`
		Record     map[string]string `json:"record"`
	}
	filter struct {
		Collections []string `json:"collections"`
		DIDs        []string `json:"dids,omitempty"`
	}
	mention struct {
		URI    string `json:"uri"`
		Author string `json:"author"`
		Kind   string `json:"kind"`
		Text   string `json:"text"`
	}
	subject struct {
		Subject string `json:"subject"`
	}
)

var post = commit{URI: "at://did:example:bob/app.bsky.feed.post/one", DID: "did:example:bob", Collection: "app.bsky.feed.post", Operation: "create", Record: map[string]string{"text": "Hello Alice!"}}

func replay[T any](data T) events.Reader[T] {
	at := time.Now().UTC()
	return func(_ context.Context, p events.Poll) (events.Batch[T], error) {
		batch := events.Batch[T]{Cursor: "1"}
		if p.Cursor == "0" && (p.MaxAge == 0 || time.Since(at) <= p.MaxAge) {
			batch.Events = []events.Event[T]{{ID: post.URI, Timestamp: at, Data: data}}
		}
		return batch, nil
	}
}

func newServer() *fastmcp.Server {
	x := events.New()
	commits := events.DefineFiltered(x, "atproto.commit", func(_ context.Context, c commit, in filter) (commit, bool, error) {
		return c, slices.Contains(in.Collections, c.Collection) && (len(in.DIDs) == 0 || slices.Contains(in.DIDs, c.DID)), nil
	})
	commits.SetReader(replay(post))
	mentions := events.DefineFiltered(x, "bsky.mention", func(_ context.Context, m mention, in subject) (mention, bool, error) {
		return m, in.Subject == "did:example:alice", nil
	})
	mentions.SetReader(replay(mention{URI: post.URI, Author: post.DID, Kind: "mention", Text: post.Record["text"]}))
	return fastmcp.New("Jetstream", fastmcp.WithExtension(x))
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
