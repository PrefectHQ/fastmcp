// Package transform holds the transforms Python FastMCP ships, for
// [fastmcp.Server.AddTransform] and [fastmcp.WithTransforms]:
//
//   - [Tools] renames tools and reshapes their arguments, Python's
//     ToolTransform and Tool.from_tool, with [Forward] for a function that
//     wraps the tool it changes.
//   - [PromptsAsTools] and [ResourcesAsTools] serve prompts and resources
//     through tools, for clients that support only tools.
//   - [RegexSearch] and [BM25Search] replace a long tool list with a search
//     tool and a tool that calls what the search finds.
//
// [fastmcp.Namespace] is Python's Namespace transform, and
// [fastmcp.WithNamespace] applies it.
package transform
