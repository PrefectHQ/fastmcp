package openapi

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// loadDocument adapts JSON Schema references for kin-openapi, which resolves
// each fragment against the entire OpenAPI document. An inline media-type
// schema can refer to its own definitions. The provider keeps that schema's
// original references for the tool input and output schemas it advertises.
func loadDocument(data []byte, root *object, expansionLimit int) error {
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = false
	_, err := loader.LoadFromData(data)
	if err == nil {
		return nil
	}
	validation := toNative(root)
	budget := expansionLimit
	if rewriteErr := qualifyInlineRefs(validation, nil, nil, &budget); rewriteErr != nil {
		return rewriteErr
	}
	if budget == expansionLimit {
		return err
	}
	// Every value in the copy came from a successful JSON decode.
	qualified, _ := json.Marshal(validation)
	_, err = loader.LoadFromData(qualified)
	return err
}

// qualifyInlineRefs rewrites each reference under a local definitions map
// to a document pointer for the loader. The byte budget bounds the extra
// space needed when many references share a long schema path.
func qualifyInlineRefs(value any, path, scope []string, budget *int) error {
	switch v := value.(type) {
	case map[string]any:
		if _, ok := v["$defs"].(map[string]any); ok && len(path) > 0 {
			scope = path
		}
		if ref, ok := v["$ref"].(string); ok && scope != nil && strings.HasPrefix(ref, defsPrefix) {
			for _, segment := range scope {
				if len(segment) >= *budget {
					return errors.New("expanded inline schema references exceed the document size limit")
				}
				*budget -= len(segment) + 1
			}
			v["$ref"] = "#/" + strings.Join(scope, "/") + ref[1:]
		}
		for k, child := range v {
			part := url.PathEscape(strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1"))
			if err := qualifyInlineRefs(child, append(path, part), scope, budget); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range v {
			if err := qualifyInlineRefs(child, append(path, strconv.Itoa(i)), scope, budget); err != nil {
				return err
			}
		}
	}
	return nil
}
