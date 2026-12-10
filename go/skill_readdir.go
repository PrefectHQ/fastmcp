package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// readDirectory answers resources/directory/read with one page of the
// direct children of a directory in the skill namespace, in URI order, at
// most the server's page size, paged by URI as skills/list is. A URI that
// is not a directory of a served skill, or not a valid directory URI, is
// -32602.
func (s *Server) readDirectory(ctx context.Context, params *skills.ReadDirectoryParams) (*skills.ReadDirectoryResult, error) {
	children, err := skills.ReadDirectory(s.skillCatalog(ctx), params.URI)
	if err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
	}
	page, next, err := pageOf(children, func(r *mcp.Resource) string { return r.URI }, params.Cursor, s.pageSize())
	if err != nil {
		return nil, err
	}
	return &skills.ReadDirectoryResult{Cacheable: s.cacheable(), Resources: page, NextCursor: next}, nil
}
