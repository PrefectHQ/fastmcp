package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestSearchNotesReturnsMatchesNewestFirst(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	got, err := client.CallToolAs[SearchResult](t.Context(), c, "search_notes", SearchArgs{Query: "release"})
	if err != nil {
		t.Fatal(err)
	}
	want := SearchResult{Notes: []Note{notes[1], notes[0]}, Complete: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestSearchNotesStopsAtLimit(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	got, err := client.CallToolAs[SearchResult](t.Context(), c, "search_notes",
		SearchArgs{Query: "release", Limit: 1, Sort: "oldest"})
	if err != nil {
		t.Fatal(err)
	}
	want := SearchResult{Notes: []Note{notes[0]}, Complete: false}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestSearchNotesRejectsEmptyQuery(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.CallTool(t.Context(), "search_notes", map[string]any{"query": ""})

	var toolErr *client.ToolCallError
	if !errors.As(err, &toolErr) || toolErr.Message != "query must not be empty" {
		t.Fatalf("got %v", err)
	}
}

func TestSearchNotesLogsAndReportsProgress(t *testing.T) {
	t.Parallel()
	rec := fastmcptest.NewRecorder()
	c := fastmcptest.Connect(t, newServer(), rec.Options()...)

	if _, err := c.CallTool(t.Context(), "search_notes", SearchArgs{Query: "rota"}); err != nil {
		t.Fatal(err)
	}

	if err := rec.Wait(t.Context(), 1+len(notes)); err != nil {
		t.Fatal(err)
	}
	if len(rec.Logs()) != 1 || len(rec.Progress()) != len(notes) {
		t.Errorf("got %d logs and %d progress notifications", len(rec.Logs()), len(rec.Progress()))
	}
}

func answer(content map[string]any) client.Option {
	return client.WithElicitationHandler(func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: content}, nil
	})
}

func TestDeleteNoteAsksFirst(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content map[string]any
		want    string
	}{
		{"confirmed", map[string]any{"yes": true}, "deleted note 7"},
		{"refused", map[string]any{"yes": false}, "kept note 7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, tr := range fastmcptest.Transports() {
				t.Run(tr.Name, func(t *testing.T) {
					t.Parallel()
					c := tr.Connect(t, newServer(), answer(tc.content))

					got, err := client.CallToolAs[string](t.Context(), c, "delete_note", DeleteArgs{ID: "7"})
					if err != nil || got != tc.want {
						t.Fatalf("got %q, %v; want %q", got, err, tc.want)
					}
				})
			}
		})
	}
}

func TestShowChartLinksTheApp(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == "show_chart" })
	if i < 0 || !reflect.DeepEqual(tools[i].Meta["ui"], map[string]any{"resourceUri": "ui://notes/chart"}) {
		t.Errorf("got tools %v", tools)
	}
}

func TestResourcesRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		uri      string
		mimeType string
		text     string
		blob     string
	}{
		{"config://settings", "application/json", `{"theme":"dark"}`, ""},
		{"ui://notes/chart", "text/html;profile=mcp-app", "<!doctype html><title>Notes</title><canvas id=chart></canvas>", ""},
		{"note://3", "text/markdown", "# On-call rota\n", ""},
		{"attachment://2026/q4/plan.pdf", "application/octet-stream", "", "contents of 2026/q4/plan.pdf"},
	}
	for _, tc := range cases {
		t.Run(tc.uri, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, newServer())

			got, err := c.ReadResource(t.Context(), tc.uri)
			if err != nil {
				t.Fatal(err)
			}
			contents := got.Contents[0]
			if contents.MIMEType != tc.mimeType || contents.Text != tc.text || string(contents.Blob) != tc.blob {
				t.Errorf("got %+v", contents)
			}
		})
	}
}

func TestReadNoteThatDoesNotExist(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.ReadResource(t.Context(), "note://99")

	if err == nil {
		t.Fatal("read a note that does not exist")
	}
}

func TestAttachmentRefusesTraversal(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.ReadResource(t.Context(), "attachment://../secrets")

	if err == nil {
		t.Fatal("read an attachment outside its directory")
	}
}

func TestReviewPrompt(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	got, err := c.GetPrompt(t.Context(), "review", map[string]string{"topic": "releases", "depth": "2"})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := got.Messages[0].Content.(*mcp.TextContent)
	if !ok || text.Text != "Review the notes about releases at depth 2." {
		t.Errorf("got %+v", got.Messages[0].Content)
	}
}

func TestIssueTriageSkillReadsBack(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	skill, err := c.ReadSkill(t.Context(), "skill://issue-triage/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for path := range skill.Files() {
		paths = append(paths, path)
	}
	if skill.Name() != "issue-triage" || !reflect.DeepEqual(paths, []string{"SKILL.md", "labels.md"}) {
		t.Errorf("got %s with files %v", skill.Name(), paths)
	}
}

func TestServerInfo(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	if got := *c.ServerInfo(); got.Name != "notes" || got.Version != "0.1.0" {
		t.Errorf("got %+v", got)
	}
}
