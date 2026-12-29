package fastmcp

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK checks the header first. A legacy initialize usually has no
// header, and names the revision in params instead of the modern _meta.
func legacyVersion(header string, body []byte) string {
	if header >= protocolVersion {
		return ""
	}
	if header != "" {
		return header
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Version string `json:"protocolVersion"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &msg) == nil && msg.Method == "initialize" {
		return msg.Params.Version
	}
	return ""
}

// The SDK sends a plain-text error for an old header and leaves requested
// empty for a legacy initialize. Translate only those refusals, after the
// SDK has enforced its media type and Accept requirements.
func legacyRefusal(body []byte) bool {
	if bytes.HasPrefix(body, []byte("Bad Request: Unsupported protocol version (")) {
		return true
	}
	var msg struct {
		Error struct {
			Code int                                `json:"code"`
			Data mcp.UnsupportedProtocolVersionData `json:"data"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &msg) == nil && msg.Error.Code == mcp.CodeUnsupportedProtocolVersion && msg.Error.Data.Requested == ""
}

func (w *statusWriter) writeLegacyError(b []byte) (int, error) {
	if !legacyRefusal(b) {
		w.ResponseWriter.WriteHeader(w.status)
		return w.ResponseWriter.Write(b)
	}
	id := w.id
	// Header validation precedes parsing. Echo only a string or number
	// from a valid JSON message, otherwise the response ID is null.
	if len(id) != 0 && id[0] != '"' && id[0] != '-' && (id[0] < '0' || id[0] > '9') {
		id = nil
	}
	data, _ := json.Marshal(mcp.UnsupportedProtocolVersionData{
		Supported: []string{protocolVersion},
		Requested: w.legacy,
	})
	msg := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   jsonrpc.Error   `json:"error"`
	}{
		JSONRPC: "2.0", ID: id,
		Error: jsonrpc.Error{Code: mcp.CodeUnsupportedProtocolVersion, Message: "Unsupported protocol version", Data: data},
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.ResponseWriter.WriteHeader(http.StatusBadRequest)
	if err := json.NewEncoder(w.ResponseWriter).Encode(msg); err != nil {
		return 0, err
	}
	return len(b), nil
}
