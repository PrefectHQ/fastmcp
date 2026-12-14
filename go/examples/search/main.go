// Command search offers BM25 search by default and regex search with -mode=regex.
package main

import (
	"context"
	"embed"
	"flag"
	"log"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

var mode = flag.String("mode", "bm25", "Search strategy (bm25 or regex)")

//go:embed samples
var files embed.FS

type (
	numbers struct {
		A int `json:"a"`
		B int `json:"b"`
	}
	factors struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	sequence struct {
		N int `json:"n"`
	}
	textArgs struct {
		Text string `json:"text"`
	}
	dirArgs struct {
		Directory string `json:"directory,omitempty" default:"samples"`
	}
	fileArgs struct {
		Path string `json:"path"`
	}
)

func newServer() *fastmcp.Server {
	return toolbox(*mode)
}

func toolbox(mode string) *fastmcp.Server {
	s := fastmcp.New("Toolbox")
	fastmcp.AddTool(s, "add", func(_ context.Context, in numbers) (int, error) { return in.A + in.B, nil }, fastmcp.Description("Add two numbers."))
	fastmcp.AddTool(s, "multiply", func(_ context.Context, in factors) (float64, error) { return in.X * in.Y, nil }, fastmcp.Description("Multiply two numbers."))
	fastmcp.AddTool(s, "fibonacci", func(_ context.Context, in sequence) ([]int64, error) {
		if in.N < 0 || in.N > 93 {
			return nil, fastmcp.Errorf("choose between 0 and 93 terms")
		}
		seq := make([]int64, in.N)
		if in.N > 1 {
			seq[1] = 1
		}
		for i := 2; i < in.N; i++ {
			seq[i] = seq[i-1] + seq[i-2]
		}
		return seq, nil
	}, fastmcp.Description("List the first n Fibonacci numbers."))
	fastmcp.AddTool(s, "reverse_string", func(_ context.Context, in textArgs) (string, error) {
		runes := []rune(in.Text)
		slices.Reverse(runes)
		return string(runes), nil
	}, fastmcp.Description("Reverse the characters in a string."))
	fastmcp.AddTool(s, "word_count", func(_ context.Context, in textArgs) (int, error) { return len(strings.Fields(in.Text)), nil }, fastmcp.Description("Count words in text."))
	fastmcp.AddTool(s, "to_uppercase", func(_ context.Context, in textArgs) (string, error) { return strings.ToUpper(in.Text), nil }, fastmcp.Description("Convert text to uppercase."))
	if mode == "regex" {
		s.AddTransform(transform.RegexSearch(transform.SearchOptions{MaxResults: 3}))
		return s
	}
	fastmcp.AddTool(s, "list_files", func(_ context.Context, in dirArgs) ([]string, error) {
		entries, err := files.ReadDir(in.Directory)
		if err != nil {
			return nil, fastmcp.Errorf("unknown sample directory")
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names, nil
	}, fastmcp.Description("List files in the sample directory."))
	fastmcp.AddTool(s, "read_file", func(_ context.Context, in fileArgs) (string, error) {
		data, err := files.ReadFile(in.Path)
		if err != nil {
			return "", fastmcp.Errorf("unknown sample file")
		}
		return string(data), nil
	}, fastmcp.Description("Read a sample file."))
	s.AddTransform(transform.BM25Search(transform.SearchOptions{MaxResults: 5, AlwaysVisible: []string{"list_files"}}))
	return s
}

func main() {
	flag.Parse()
	if *mode != "regex" && *mode != "bm25" {
		log.Fatal("choose bm25 or regex")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
