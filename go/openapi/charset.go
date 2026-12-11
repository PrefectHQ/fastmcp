package openapi

import (
	"fmt"
	"mime"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/transform"
)

// contentEncoding looks up the charset declared by a media type. A missing
// charset uses UTF-8, the default for httpx response text and raw request bodies.
func contentEncoding(contentType string) (string, encoding.Encoding) {
	_, params, _ := mime.ParseMediaType(contentType)
	name := strings.ToLower(params["charset"])
	switch name {
	case "", "utf-8", "utf8":
		return name, encoding.Nop
	case "latin-1", "latin1":
		return name, charmap.ISO8859_1
	}
	enc, _ := ianaindex.MIME.Encoding(name)
	return name, enc
}

func encodeText(text, contentType string) ([]byte, error) {
	name, enc := contentEncoding(contentType)
	if enc == nil {
		return nil, fmt.Errorf("unsupported request charset %q", name)
	}
	encoded, n, err := transform.String(enc.NewEncoder(), text)
	if err != nil {
		r, _ := utf8.DecodeRuneInString(text[n:])
		return nil, fmt.Errorf("the body has %q, which %s cannot encode", r, name)
	}
	return []byte(encoded), nil
}

// responseText honors the response charset for tool text, resource text,
// and HTTP errors. Unknown encodings fall back to UTF-8 as httpx does.
func responseText(body []byte, contentType string) string {
	_, enc := contentEncoding(contentType)
	if enc != nil && enc != encoding.Nop {
		decoded, _, err := transform.Bytes(enc.NewDecoder(), body)
		if err == nil {
			return string(decoded)
		}
	}
	return strings.ToValidUTF8(string(body), string(utf8.RuneError))
}
