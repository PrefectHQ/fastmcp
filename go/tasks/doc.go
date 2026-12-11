// Package tasks runs tool calls as background tasks under the tasks
// extension (io.modelcontextprotocol/tasks, SEP-2663), as Python FastMCP's
// fastmcp-tasks package does. The server answers a call with a task
// instead of the result; the client polls tasks/get until the task ends,
// answers its input requests with tasks/update, and may cancel it with
// tasks/cancel.
//
// Register an [Extension] with [fastmcp.WithExtension], and declare which
// tools run as tasks with [Tool]. The tool's own code does not change:
// what it asks for with [fastmcp.Elicit] or [fastmcp.NeedInput] becomes
// the task's input requests, and what it reports with [fastmcp.Progress]
// becomes the task's status message.
//
// Tasks live in the server's memory, as with Python FastMCP's memory://
// backend: a server that stops forgets them, and replicas do not share
// them.
package tasks
