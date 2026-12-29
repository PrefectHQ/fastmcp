package transform

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// BM25 Okapi's parameters, Python FastMCP's defaults.
const (
	bm25K1 = 1.5
	bm25B  = 0.75
)

// bm25Matches returns the tools that rank highest for query, at most
// limit, leaving out those that share no term with it. Tools that rank
// the same keep their list order.
func bm25Matches(tools []*mcp.Tool, query string, limit int) []*mcp.Tool {
	terms := tokenize(query)
	docs := make([]map[string]int, len(tools))
	lengths := make([]int, len(tools))
	df := map[string]int{}
	total := 0
	for i, t := range tools {
		tokens := tokenize(searchableText(t))
		lengths[i] = len(tokens)
		total += len(tokens)
		docs[i] = map[string]int{}
		for _, tok := range tokens {
			if docs[i][tok] == 0 {
				df[tok]++
			}
			docs[i][tok]++
		}
	}
	if len(terms) == 0 || len(tools) == 0 {
		return nil
	}
	n := float64(len(tools))
	avg := float64(total) / n
	scores := make([]float64, len(tools))
	for _, term := range terms {
		if df[term] == 0 {
			continue
		}
		idf := math.Log((n-float64(df[term])+0.5)/(float64(df[term])+0.5) + 1)
		for i, doc := range docs {
			tf := float64(doc[term])
			if tf == 0 {
				continue
			}
			scores[i] += idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*float64(lengths[i])/avg))
		}
	}
	order := make([]int, len(tools))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	var out []*mcp.Tool
	for _, i := range order[:min(limit, len(order))] {
		if scores[i] > 0 {
			out = append(out, tools[i])
		}
	}
	return out
}

// tokenize returns the words of text, runs of two or more letters and
// numbers, after NFKC normalization and case folding, as Python FastMCP's
// [^\W_]{2,} after unicodedata.normalize("NFKC", text).casefold(). NFKC
// turns a ligature such as U+FB01 into the letters it joins.
func tokenize(text string) []string {
	folded := cases.Fold().String(norm.NFKC.String(text))
	words := strings.FieldsFunc(folded, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	return slices.DeleteFunc(words, func(w string) bool { return len([]rune(w)) < 2 })
}
