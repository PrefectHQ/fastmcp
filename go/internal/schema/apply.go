package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
)

// Apply fills in defaults for missing properties, then validates. It returns
// the JSON to decode into the Go type. Missing or null arguments count as an
// empty object, as they do in the SDK.
func (s *Schema) Apply(raw json.RawMessage) (json.RawMessage, error) {
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if v == nil {
		v = map[string]any{}
	}
	err = s.resolved.ApplyDefaults(&v)
	if err == nil {
		if err = s.resolved.Validate(v); err != nil {
			err = describe(err)
		}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

var errTrailingData = errors.New("arguments hold more than one JSON value")

// decode reads raw with every number as an int64, a uint64, or a float64.
// Decoding into float64 alone would change integers above 2^53, and leaving
// json.Number in place would fail validation, because jsonschema-go treats
// a json.Number as a string.
func decode(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errTrailingData
	}
	return numbers(v)
}

// numbers replaces each json.Number in v. An integer written as a float,
// such as 3.0 or 1e2, becomes a float64 that marshals without a fraction, so
// it still decodes into a Go integer field after validation accepts it.
func numbers(v any) (any, error) {
	switch v := v.(type) {
	case json.Number:
		return number(v)
	case map[string]any:
		for k, e := range v {
			n, err := numbers(e)
			if err != nil {
				return nil, err
			}
			v[k] = n
		}
	case []any:
		for i, e := range v {
			n, err := numbers(e)
			if err != nil {
				return nil, err
			}
			v[i] = n
		}
	}
	return v, nil
}

func number(n json.Number) (any, error) {
	if i, err := n.Int64(); err == nil {
		return i, nil
	}
	if u, err := strconv.ParseUint(n.String(), 10, 64); err == nil {
		return u, nil
	}
	f, err := n.Float64()
	return f, err
}
