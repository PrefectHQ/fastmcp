// Package events serves the events extension (SEP-3415), as Python
// FastMCP's fastmcp_events package does: event types a client lists,
// polls, subscribes to over a stream that the server pushes each event
// on, or receives by signed webhook.
//
// Build an [Extension] with [New], register it on a server with
// [fastmcp.WithExtension], and declare its event types with [Define] or
// [DefineFiltered]. Record events with [Type.Emit], from a source the
// extension runs (see [Extension.Source]), or serve a type from an
// upstream's history with [Type.SetReader].
//
// Experimental: this API may change in any release, as Python's may.
package events
