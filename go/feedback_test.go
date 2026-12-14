package fastmcp_test

import (
	"context"
	"errors"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestFeedbackToolDeliversTheReport(t *testing.T) {
	t.Parallel()
	var got fastmcp.FeedbackReport
	s := fastmcp.New("fb")
	fastmcp.AddFeedbackTool(s, func(_ context.Context, r fastmcp.FeedbackReport) error {
		got = r
		return nil
	})

	res := callTool(t, connect(t, s), "submit_feedback", map[string]any{
		"task": "Find my order", "description": "Scanned every order", "suggestion": "Add search",
	})

	want := fastmcp.FeedbackReport{Task: "Find my order", Description: "Scanned every order", Suggestion: "Add search"}
	if got != want || resultJSON(t, res) != `{"content":[{"type":"text","text":"Feedback received."}],"structuredContent":{"result":"Feedback received."}}` {
		t.Fatalf("report %+v, result %s", got, resultJSON(t, res))
	}
}

func TestFeedbackToolListing(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("fb")
	fastmcp.AddFeedbackTool(s, func(context.Context, fastmcp.FeedbackReport) error { return nil }, fastmcp.Tags("feedback"))

	got := wireJSON(t, listedTool(t, connect(t, s), "submit_feedback"))

	want := `{"_meta":{"fastmcp":{"tags":["feedback"]}},"annotations":{"destructiveHint":false,"idempotentHint":false,"readOnlyHint":false},` +
		`"description":"Report a missing capability, unexpected behavior, or workaround to the server maintainer.\n\nSubmit once per task when you have specific feedback. Omit credentials and personal details.",` +
		`"inputSchema":{"additionalProperties":false,"properties":{` +
		`"description":{"description":"What you tried, what happened, and how it affected the task.","type":"string"},` +
		`"suggestion":{"description":"A change that would have helped, if known.","type":"string"},` +
		`"task":{"description":"What you were trying to accomplish.","type":"string"},` +
		`"tool_name":{"description":"The relevant tool, if one exists.","type":"string"}},"required":["task","description"],"type":"object"},"name":"submit_feedback",` +
		`"outputSchema":{"properties":{"result":{"type":"string"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true}}`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestFeedbackToolHandlerFailureIsAToolError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("fb")
	fastmcp.AddFeedbackTool(s, func(context.Context, fastmcp.FeedbackReport) error { return errors.New("Inbox unavailable") })

	res := callTool(t, connect(t, s), "submit_feedback", map[string]any{"task": "Search", "description": "Timed out"})

	if want := `{"content":[{"type":"text","text":"Error calling tool 'submit_feedback': Inbox unavailable"}],"isError":true}`; resultJSON(t, res) != want {
		t.Fatalf("got %s", resultJSON(t, res))
	}
}
