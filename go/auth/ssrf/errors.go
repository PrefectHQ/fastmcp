package ssrf

import "errors"

// ErrUnsafeURL is wrapped by every error that refuses a URL before or while
// connecting: a URL that is not https, has no host, has an invalid port, or
// resolves to an address that IsAllowed refuses.
var ErrUnsafeURL = errors.New("ssrf: unsafe URL")

// ErrFetch is wrapped by every error from a fetch that was allowed but failed:
// a status that is not allowed, a response over the size cap, a timeout, or a
// connection error.
var ErrFetch = errors.New("ssrf: fetch failed")

// ssrfError carries the message FastMCP's Python ssrf module uses for the same
// failure, so a caller that shows it reads the same text in both ports. The
// kind is ErrUnsafeURL or ErrFetch; cause, when set, is the error that led to
// it.
type ssrfError struct {
	kind  error
	msg   string
	cause error
}

func (e *ssrfError) Error() string { return e.msg }

func (e *ssrfError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.kind}
	}
	return []error{e.kind, e.cause}
}

func unsafeURL(msg string) error { return &ssrfError{kind: ErrUnsafeURL, msg: msg} }

func fetchFailed(msg string, cause error) error {
	return &ssrfError{kind: ErrFetch, msg: msg, cause: cause}
}
