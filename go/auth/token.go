package auth

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The limits joserfc puts on the segments of a compact JWS, which Python
// FastMCP's verifier inherits. A 4096-bit RSA signature takes 683 of the
// 1024 signature bytes.
const (
	maxHeaderSegment    = 512
	maxPayloadSegment   = 128000
	maxSignatureSegment = 1024
)

// segmentEncoding decodes base64url as joserfc does: without padding, and
// with no bits set past the end of the data, so a segment has one spelling.
var segmentEncoding = base64.RawURLEncoding.Strict()

// A jws is a compact JWS whose header passed the checks.
type jws struct {
	header       map[string]any
	signingInput string
	payload      []byte
	signature    []byte
}

// parseJWS splits a compact JWS and checks its header as joserfc and Python
// FastMCP do, before any key is looked up.
func parseJWS(token string) (*jws, error) {
	if len(token) > maxHeaderSegment+maxPayloadSegment+maxSignatureSegment {
		return nil, errors.New("the token is too long")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("the token does not have three parts")
	}
	if len(parts[0]) > maxHeaderSegment || len(parts[1]) > maxPayloadSegment || len(parts[2]) > maxSignatureSegment {
		return nil, errors.New("a part of the token is too long")
	}
	raw, err := segmentEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("the header does not decode: %w", err)
	}
	header, err := decodeObject(raw)
	if err != nil {
		return nil, fmt.Errorf("the header is not a JSON object: %w", err)
	}
	if err = checkHeader(header); err != nil {
		return nil, err
	}
	// With b64 false, RFC 7797 signs the payload as it is, unencoded.
	payload := []byte(parts[1])
	if header["b64"] != false {
		if payload, err = segmentEncoding.DecodeString(parts[1]); err != nil {
			return nil, fmt.Errorf("the payload does not decode: %w", err)
		}
	}
	signature, err := segmentEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("the signature does not decode: %w", err)
	}
	return &jws{header: header, signingInput: parts[0] + "." + parts[1], payload: payload, signature: signature}, nil
}

// decodeObject decodes data that must be one JSON object, with numbers as
// json.Number.
func decodeObject(data []byte) (map[string]any, error) {
	var value map[string]any
	if err := decodeJSON(data, &value); err != nil {
		return nil, err
	}
	if value == nil {
		return nil, errors.New("null")
	}
	return value, nil
}

// headerParameters are the JWS header parameters joserfc knows, with the
// check each value must pass. A crit header may name only these.
var headerParameters = map[string]func(any) bool{
	"alg":      isString,
	"b64":      isBool,
	"crit":     isStringList,
	"cty":      isString,
	"jku":      isURL,
	"jwk":      isObject,
	"kid":      isString,
	"typ":      isString,
	"x5c":      isStringList,
	"x5t":      isString,
	"x5t#S256": isString,
	"x5u":      isURL,
}

// checkHeader checks a JWS header: alg is present, each known parameter
// has a valid value, crit names only parameters the header has and the
// verifier knows, as RFC 7515 requires, and b64 false is named in crit, as
// RFC 7797 requires.
func checkHeader(header map[string]any) error {
	if _, ok := header["alg"]; !ok {
		return errors.New("the header has no alg")
	}
	for name, value := range header {
		if check, known := headerParameters[name]; known && !check(value) {
			return fmt.Errorf("the header's %s is not valid", name)
		}
	}
	crit, _ := header["crit"].([]any)
	for _, item := range crit {
		name, _ := item.(string)
		_, has := header[name]
		if _, known := headerParameters[name]; !has || !known {
			return fmt.Errorf("the header's crit names %v, which is not supported", name)
		}
	}
	if b64, ok := header["b64"]; ok && b64 != true && !slices.Contains(crit, any("b64")) {
		return errors.New("the header's b64 is false, but crit does not name it")
	}
	return nil
}

func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func isBool(value any) bool {
	_, ok := value.(bool)
	return ok
}

func isObject(value any) bool {
	_, ok := value.(map[string]any)
	return ok
}

func isURL(value any) bool {
	s, ok := value.(string)
	return ok && (strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://"))
}

func isStringList(value any) bool {
	list, ok := value.([]any)
	return ok && !slices.ContainsFunc(list, func(item any) bool { return !isString(item) })
}
