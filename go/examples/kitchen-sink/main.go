// Command kitchen-sink is an MCP server for notes that uses every kind of
// component fastmcp-go offers: tools with logging, progress, errors,
// elicitation, and an app; fixed resources; resource templates; a prompt;
// and a skill.
//
// Run it from the repository root. It serves stdio by default:
//
//	go run ./examples/kitchen-sink
//
// Set FASTMCP_TRANSPORT=http to serve Streamable HTTP at
// http://127.0.0.1:8000/mcp instead.
package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/skills"
)

//go:embed skills/issue-triage
var skillFiles embed.FS

type Note struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

var notes = []Note{
	{ID: "1", Title: "Release checklist"},
	{ID: "2", Title: "Release notes template"},
	{ID: "3", Title: "On-call rota"},
}

type SearchArgs struct {
	Query string `json:"query" jsonschema:"Words to search for"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum results" default:"10"`
	Sort  string `json:"sort,omitempty" jsonschema:"Result order" enum:"newest,oldest" default:"newest"`
}

type SearchResult struct {
	Notes    []Note `json:"notes"`
	Complete bool   `json:"complete" jsonschema:"False when more notes match than limit"`
}

func searchNotes(ctx context.Context, in SearchArgs) (SearchResult, error) {
	if in.Query == "" {
		return SearchResult{}, fastmcp.Errorf("query must not be empty")
	}
	fastmcp.Logger(ctx).Info("searching", "query", in.Query)
	var found []Note
	for i, n := range notes {
		fastmcp.Progress(ctx, float64(i+1), float64(len(notes)), "")
		if strings.Contains(strings.ToLower(n.Title), strings.ToLower(in.Query)) {
			found = append(found, n)
		}
	}
	if in.Sort == "newest" {
		found = reversed(found)
	}
	complete := len(found) <= in.Limit
	return SearchResult{Notes: found[:min(len(found), in.Limit)], Complete: complete}, nil
}

func reversed(ns []Note) []Note {
	out := make([]Note, len(ns))
	for i, n := range ns {
		out[len(ns)-1-i] = n
	}
	return out
}

type DeleteArgs struct {
	ID string `json:"id" jsonschema:"The note to delete"`
}

type Confirm struct {
	Yes bool `json:"yes" jsonschema:"Delete the note"`
}

func deleteNote(ctx context.Context, in DeleteArgs) (string, error) {
	answer, err := fastmcp.Elicit[Confirm](ctx, "confirm", "Delete note "+in.ID+"?")
	if err != nil {
		return "", err
	}
	if !answer.Accepted() || !answer.Value.Yes {
		return "kept note " + in.ID, nil
	}
	return "deleted note " + in.ID, nil
}

func settings(context.Context) (map[string]string, error) {
	return map[string]string{"theme": "dark"}, nil
}

func chartHTML(context.Context) (string, error) {
	return "<!doctype html><title>Notes</title><canvas id=chart></canvas>", nil
}

type NoteParams struct {
	ID string `json:"id"`
}

func readNote(_ context.Context, p NoteParams) (string, error) {
	for _, n := range notes {
		if n.ID == p.ID {
			return "# " + n.Title + "\n", nil
		}
	}
	return "", fmt.Errorf("note %s: %w", p.ID, fastmcp.ErrNotFound)
}

type AttachmentParams struct {
	Path string `json:"path"`
}

func readAttachment(_ context.Context, p AttachmentParams) ([]byte, error) {
	return []byte("contents of " + p.Path), nil
}

type ReviewArgs struct {
	Topic string `json:"topic" jsonschema:"What to review"`
	Depth int    `json:"depth,omitempty" jsonschema:"How closely to look, from 1 to 3" default:"1"`
}

func review(_ context.Context, a ReviewArgs) (string, error) {
	return fmt.Sprintf("Review the notes about %s at depth %d.", a.Topic, a.Depth), nil
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("notes",
		fastmcp.WithVersion("0.1.0"),
		fastmcp.WithInstructions("Search before you delete."))

	fastmcp.AddTool(s, "search_notes", searchNotes,
		fastmcp.Description("Search note titles. Returns at most limit notes."),
		fastmcp.ReadOnly(), fastmcp.Tags("notes"))
	fastmcp.AddTool(s, "delete_note", deleteNote,
		fastmcp.Description("Delete one note after the user confirms."))
	fastmcp.AddTool(s, "show_chart", searchNotes,
		fastmcp.Description("Show the notes that match a query as a chart."),
		fastmcp.UI("ui://notes/chart"))

	fastmcp.AddResource(s, "config://settings", settings)
	fastmcp.AddResource(s, "ui://notes/chart", chartHTML, fastmcp.MIMEType(fastmcp.MIMETypeApp))
	fastmcp.AddResourceTemplate(s, "note://{id}", readNote, fastmcp.MIMEType("text/markdown"))
	fastmcp.AddResourceTemplate(s, "attachment://{path*}", readAttachment)

	fastmcp.AddPrompt(s, "review", review, fastmcp.Description("Start a review of some notes."))

	s.AddSkill(skills.Must(skills.FromFS(skillFiles, "skills/issue-triage")))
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
