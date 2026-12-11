package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
)

// An object is a JSON object that keeps its keys in document order.
// Python FastMCP reads documents into dicts, which keep that order, and
// several of its choices follow it: the first media type of a request
// body, the first success response, the path order that decides which of
// two same-named operations gets a suffix, and the text it writes about a
// discriminator's variants. A JSON value here is nil, a bool, a
// json.Number, a string, a []any, or an *object.
type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object { return &object{vals: map[string]any{}} }

// objectOf builds an object from alternating keys and values.
func objectOf(pairs ...any) *object {
	o := newObject()
	for i := 0; i+1 < len(pairs); i += 2 {
		o.set(pairs[i].(string), pairs[i+1]) //nolint:errcheck,forcetypeassert // callers pass string keys
	}
	return o
}

// The read methods accept a nil object, which is empty.

func (o *object) get(key string) any {
	if o == nil {
		return nil
	}
	return o.vals[key]
}

func (o *object) has(key string) bool {
	if o == nil {
		return false
	}
	_, ok := o.vals[key]
	return ok
}

// set replaces the value of key, or adds key last.
func (o *object) set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

func (o *object) del(key string) {
	if _, ok := o.vals[key]; !ok {
		return
	}
	delete(o.vals, key)
	for i, k := range o.keyList() {
		if k == key {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			return
		}
	}
}

func (o *object) keyList() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

func (o *object) len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// clone returns a shallow copy, as Python's dict.copy does.
func (o *object) clone() *object {
	c := &object{keys: append([]string(nil), o.keys...), vals: make(map[string]any, len(o.vals))}
	for k, v := range o.vals {
		c.vals[k] = v
	}
	return c
}

// without returns a shallow copy without the given keys.
func (o *object) without(keys ...string) *object {
	c := o.clone()
	for _, k := range keys {
		c.del(k)
	}
	return c
}

// obj returns the value of key when it is an object.
func (o *object) obj(key string) (*object, bool) {
	v, ok := o.get(key).(*object)
	return v, ok
}

// str returns the value of key when it is a string.
func (o *object) str(key string) (string, bool) {
	v, ok := o.get(key).(string)
	return v, ok
}

// list returns the value of key when it is an array.
func (o *object) list(key string) ([]any, bool) {
	v, ok := o.get(key).([]any)
	return v, ok
}

// truthy reports whether key holds a value Python reads as true.
func (o *object) truthy(key string) bool { return truthy(o.get(key)) }

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	case []any:
		return len(v) > 0
	}
	o, _ := v.(*object)
	return o.len() > 0
}

// MarshalJSON writes the object's keys in order.
func (o *object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keyList() {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, _ := json.Marshal(k)
		buf.Write(key)
		buf.WriteByte(':')
		val, err := marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		buf.Write(val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// marshal encodes v without escaping <, >, and &, as Python does.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// maxDepth bounds how deeply a document may nest arrays and objects, so a
// hostile document cannot exhaust the stack of the code that walks it.
const maxDepth = 512

var errTooDeep = fmt.Errorf("nested more than %d levels deep", maxDepth)

// decode reads one JSON value from data, with objects as *object and
// numbers as json.Number.
func decode(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the top-level value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	tok, tokenErr := dec.Token()
	if tokenErr != nil {
		return nil, tokenErr
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth >= maxDepth {
		return nil, errTooDeep
	}
	if delim == '[' {
		list := []any{}
		for dec.More() {
			v, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	o := newObject()
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		v, err := decodeValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		o.set(tok.(string), v) //nolint:errcheck,forcetypeassert // the decoder returns object keys as strings
	}
	_, err := dec.Token()
	return o, err
}

// equal reports whether a and b are the same JSON value, as Python's ==
// compares dicts: key order does not matter, and 1 equals 1.0.
func equal(a, b any) bool {
	switch a := a.(type) {
	case *object:
		b, ok := b.(*object)
		if !ok || a.len() != b.len() {
			return false
		}
		for _, k := range a.keyList() {
			if !b.has(k) || !equal(a.vals[k], b.vals[k]) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !equal(a[i], b[i]) {
				return false
			}
		}
		return true
	case json.Number:
		b, ok := b.(json.Number)
		if !ok {
			return false
		}
		return equalNumbers(a, b)
	}
	return a == b
}

// equalNumbers compares unbounded JSON integers and Python-style binary64
// floats. A float equals an integer only when its exact value is that integer.
func equalNumbers(a, b json.Number) bool {
	aFloat := strings.ContainsAny(string(a), ".Ee")
	bFloat := strings.ContainsAny(string(b), ".Ee")
	switch {
	case !aFloat && !bFloat:
		return a == b || a == "-0" && b == "0" || a == "0" && b == "-0"
	case aFloat && bFloat:
		x, _ := a.Float64()
		y, _ := b.Float64()
		return x == y
	case aFloat:
		a, b = b, a
	}
	f, _ := b.Float64()
	n, accuracy := big.NewFloat(f).Int(nil)
	return n != nil && accuracy == big.Exact && (n.String() == string(a) || n.Sign() == 0 && a == "-0")
}

// containsValue reports whether list holds a value equal to v.
func containsValue(list []any, v any) bool {
	for _, item := range list {
		if equal(item, v) {
			return true
		}
	}
	return false
}

// toNative converts a value to the types encoding/json decodes into, so
// that it can leave the package as plain Go values.
func toNative(v any) any {
	switch v := v.(type) {
	case *object:
		out := make(map[string]any, v.len())
		for _, k := range v.keyList() {
			out[k] = toNative(v.vals[k])
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = toNative(item)
		}
		return out
	}
	return v
}
