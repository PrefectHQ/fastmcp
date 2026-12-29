package oauth

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// maxBodySize caps a request body, as the MCP SDK's
// RequestBodyLimitMiddleware does, at 4 MiB.
const maxBodySize = 4 << 20

// form holds request parameters as Starlette reads them: the last value of
// a repeated name wins.
type form map[string]string

// get returns the value of name and whether the request had it.
func (f form) get(name string) (string, bool) {
	v, ok := f[name]
	return v, ok
}

// ptr returns the value of name, or nil when the request did not have it.
func (f form) ptr(name string) *string {
	if v, ok := f[name]; ok {
		return &v
	}
	return nil
}

// parseQuery reads a query string or a form body as Starlette does, with
// Python's parse_qsl and blank values kept: + is a space, and a % that
// starts no escape stays as it is.
func parseQuery(s string) form {
	f := form{}
	for pair := range strings.SplitSeq(s, "&") {
		if pair == "" {
			continue
		}
		name, value, _ := strings.Cut(pair, "=")
		f[pyUnquote(strings.ReplaceAll(name, "+", " "))] = pyUnquote(strings.ReplaceAll(value, "+", " "))
	}
	return f
}

// errBodyTooLarge is a body over maxBodySize.
var errBodyTooLarge = errors.New("oauth: request body too large")

// readBody reads the whole body, up to limit bytes.
func readBody(r *http.Request, limit int64) ([]byte, error) {
	if r.ContentLength > limit {
		return nil, errBodyTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	// A server serving these routes may set a lower limit of its own, as
	// fastmcp.MaxRequestBodyBytes does, which ends the read with an
	// *http.MaxBytesError.
	if _, over := errors.AsType[*http.MaxBytesError](err); over {
		return nil, errBodyTooLarge
	}
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errBodyTooLarge
	}
	return body, nil
}

// readForm reads a form body as Starlette's request.form() does: URL
// encoded or multipart, and empty for any other content type. Only the
// body counts; parameters in the URL are not read, so a client secret in a
// query string is never seen.
func readForm(r *http.Request) (form, error) {
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mediaType {
	case "application/x-www-form-urlencoded":
		body, err := readBody(r, maxBodySize)
		if err != nil {
			return nil, err
		}
		return parseQuery(string(body)), nil
	case "multipart/form-data":
		return readMultipart(r, params["boundary"])
	}
	return form{}, nil
}

// multipartError is a multipart body Starlette refuses with a 400 and the
// message here.
type multipartError string

func (e multipartError) Error() string { return string(e) }

// readMultipart reads the text fields of a multipart body. A file field is
// left out, as Starlette's form gives an upload, not a string, for it.
func readMultipart(r *http.Request, boundary string) (form, error) {
	if boundary == "" {
		return nil, multipartError("Missing boundary in multipart.")
	}
	body, err := readBody(r, maxBodySize)
	if err != nil {
		return nil, err
	}
	req := &http.Request{Header: http.Header{"Content-Type": {"multipart/form-data; boundary=" + boundary}}, Body: io.NopCloser(strings.NewReader(string(body)))}
	if req.ParseMultipartForm(maxBodySize) != nil {
		return nil, multipartError("Invalid multipart data.")
	}
	f := form{}
	for name, values := range req.MultipartForm.Value {
		f[name] = values[len(values)-1]
	}
	return f, nil
}

// route serves a handler for some methods, answering others as Starlette's
// Route does: 405 with an Allow header. A route that allows GET allows HEAD.
func route(handler http.Handler, methods ...string) http.Handler {
	if slices.Contains(methods, http.MethodGet) {
		methods = append(methods, http.MethodHead)
	}
	slices.Sort(methods)
	allow := strings.Join(methods, ", ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(methods, r.Method) {
			w.Header().Set("Allow", allow)
			plainText(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return
		}
		handler.ServeHTTP(w, r)
	})
}

// The CORS policy of the routes a browser client calls, Starlette's
// CORSMiddleware with any origin and the MCP-Protocol-Version header, as
// the MCP SDK sets it.
const (
	preflightVary = "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network"
	allowHeaders  = "Accept, Accept-Language, Content-Language, Content-Type, mcp-protocol-version"
)

// cors lets a page on any origin call handler with the given methods, and
// answers its preflight requests.
func cors(handler http.Handler, methods ...string) http.Handler {
	slices.Sort(methods)
	allowMethods := strings.Join(methods, ", ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		origin, hasOrigin := r.Header["Origin"]
		if _, preflight := r.Header["Access-Control-Request-Method"]; hasOrigin && preflight && r.Method == http.MethodOptions {
			h.Set("Vary", preflightVary)
			h.Set("Access-Control-Allow-Origin", "*")
			h.Set("Access-Control-Allow-Methods", allowMethods)
			h.Set("Access-Control-Max-Age", "600")
			h.Set("Access-Control-Allow-Headers", allowHeaders)
			if failures := preflightFailures(r.Header, methods); len(failures) > 0 {
				plainText(w, http.StatusBadRequest, "Disallowed CORS "+strings.Join(failures, ", "))
				return
			}
			plainText(w, http.StatusOK, "OK")
			return
		}
		if hasOrigin {
			// Starlette answers a request that carries cookies with its
			// own origin, since a browser refuses * for one.
			if _, cookie := r.Header["Cookie"]; cookie {
				h.Set("Access-Control-Allow-Origin", origin[0])
				h.Add("Vary", "Origin")
			} else {
				h.Set("Access-Control-Allow-Origin", "*")
			}
		}
		handler.ServeHTTP(w, r)
	})
}

// preflightFailures returns what a preflight asks for that the policy does
// not allow, in Starlette's order and words.
func preflightFailures(header http.Header, methods []string) []string {
	var failures []string
	if !slices.Contains(methods, header.Get("Access-Control-Request-Method")) {
		failures = append(failures, "method")
	}
	if requested, ok := header["Access-Control-Request-Headers"]; ok {
		allowed := strings.Split(strings.ToLower(allowHeaders), ", ")
		for name := range strings.SplitSeq(requested[0], ",") {
			if !slices.Contains(allowed, strings.TrimSpace(strings.ToLower(name))) {
				failures = append(failures, "headers")
				break
			}
		}
	}
	if _, ok := header["Access-Control-Request-Private-Network"]; ok {
		failures = append(failures, "private-network")
	}
	return failures
}

func plainText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}

// writeJSON writes v as pydantic writes it, with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := marshalPython(v)
	if err != nil {
		internalError(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body) //nolint:gosec // The body is JSON, served as application/json, so a browser does not render it.
}

// internalError answers as Starlette does for an exception a handler does
// not catch, without its text.
func internalError(w http.ResponseWriter) {
	plainText(w, http.StatusInternalServerError, "Internal Server Error")
}

// tooLarge answers a body over maxBodySize, as the MCP SDK does.
func tooLarge(w http.ResponseWriter) {
	plainText(w, http.StatusRequestEntityTooLarge, "Request body too large")
}

// bodyFailed answers a request whose body could not be read.
func bodyFailed(w http.ResponseWriter, err error) {
	var multipartErr multipartError
	switch {
	case errors.Is(err, errBodyTooLarge):
		tooLarge(w)
	case errors.As(err, &multipartErr):
		plainText(w, http.StatusBadRequest, multipartErr.Error())
	default:
		internalError(w)
	}
}

// redirect answers with a 302 to location, written as Starlette's
// RedirectResponse quotes it, and Cache-Control: no-store.
func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", pyQuote(location, ":/%#?=@[]!$&'()*+,;"))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusFound)
}

// pyQuote percent-encodes every byte of s but ASCII letters, digits, _.-~,
// and the bytes in safe, as Python's urllib.parse.quote does.
func pyQuote(s, safe string) string {
	var out strings.Builder
	for i := range len(s) {
		c := s[i]
		if isASCIILetter(c) || '0' <= c && c <= '9' || strings.IndexByte("_.-~", c) >= 0 || strings.IndexByte(safe, c) >= 0 {
			out.WriteByte(c)
			continue
		}
		out.WriteString("%" + strings.ToUpper(strconv.FormatUint(uint64(c)|0x100, 16)[1:]))
	}
	return out.String()
}

// pyListRepr writes a list of strings as Python's repr does, as the MCP
// SDK puts one in an error description.
func pyListRepr(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		quote := "'"
		if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
			quote = `"`
		}
		escaped := strings.ReplaceAll(s, `\`, `\\`)
		if quote == "'" {
			escaped = strings.ReplaceAll(escaped, "'", `\'`)
		}
		parts[i] = quote + escaped + quote
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// A responseRecorder holds a response so a handler that wraps another
// can change it before it is sent, as Python FastMCP's handlers do with
// the MCP SDK's.
type responseRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newResponseRecorder() *responseRecorder {
	return &responseRecorder{header: http.Header{}, status: http.StatusOK}
}

func (rec *responseRecorder) Header() http.Header { return rec.header }

func (rec *responseRecorder) WriteHeader(status int) { rec.status = status }

func (rec *responseRecorder) Write(b []byte) (int, error) { return rec.body.Write(b) }

// replay sends the recorded response.
func (rec *responseRecorder) replay(w http.ResponseWriter) {
	for name, values := range rec.header {
		w.Header()[name] = values
	}
	w.WriteHeader(rec.status)
	_, _ = w.Write(rec.body.Bytes())
}
