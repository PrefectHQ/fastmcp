package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A FeedbackReport is what an agent sends through the tool that
// [AddFeedbackTool] registers.
type FeedbackReport struct {
	// Task is what the agent was trying to accomplish.
	Task string `json:"task" jsonschema:"What you were trying to accomplish."`
	// Description is what the agent tried, what happened, and how it
	// affected the task.
	Description string `json:"description" jsonschema:"What you tried, what happened, and how it affected the task."`
	// ToolName is the tool the feedback is about, when there is one.
	ToolName string `json:"tool_name,omitempty" jsonschema:"The relevant tool, if one exists."`
	// Suggestion is a change that would have helped, when the agent knows
	// of one.
	Suggestion string `json:"suggestion,omitempty" jsonschema:"A change that would have helped, if known."`
}

const feedbackDescription = "Report a missing capability, unexpected behavior, or workaround to the server maintainer.\n\n" +
	"Submit once per task when you have specific feedback. Omit credentials and personal details."

// AddFeedbackTool registers a tool named submit_feedback that lets an agent
// tell the server's maintainers about a missing capability, an unexpected
// behavior, or a workaround. Each report goes to handler, and the agent
// gets "Feedback received." once handler returns. When handler returns an
// error, the agent gets a tool error, as the other tools do. This is
// Python FastMCP's create_feedback_tool.
//
// The tool is not read-only and not destructive. opts can add tags, an
// icon, or anything else a tool takes; they follow the defaults, so a
// [Description] replaces the one the agent reads.
func AddFeedbackTool(s *Server, handler func(context.Context, FeedbackReport) error, opts ...ToolOption) {
	notDestructive := false
	defaults := []ToolOption{
		Description(feedbackDescription),
		ToolAnnotations(mcp.ToolAnnotations{DestructiveHint: &notDestructive}),
	}
	AddTool(s, "submit_feedback", func(ctx context.Context, report FeedbackReport) (string, error) {
		if err := handler(ctx, report); err != nil {
			return "", err
		}
		return "Feedback received.", nil
	}, append(defaults, opts...)...)
}
