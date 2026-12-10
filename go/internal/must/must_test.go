package must_test

import (
	"errors"
	"testing"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

var errBroken = errors.New("broken")

func recovered(f func()) (r any) {
	defer func() { r = recover() }()
	f()
	return nil
}

func TestValueReturnsTheValue(t *testing.T) {
	t.Parallel()
	if got := must.Value(42, nil); got != 42 {
		t.Fatalf("got %d", got)
	}
}

func TestValuePanicsOnError(t *testing.T) {
	t.Parallel()
	got := recovered(func() { must.Value(0, errBroken) })
	if got != errBroken { //nolint:errorlint // the panic value is the error itself
		t.Fatalf("got %v", got)
	}
}

func TestOKAcceptsNil(t *testing.T) {
	t.Parallel()
	if got := recovered(func() { must.OK(nil) }); got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestOKPanicsOnError(t *testing.T) {
	t.Parallel()
	got := recovered(func() { must.OK(errBroken) })
	if got != errBroken { //nolint:errorlint // the panic value is the error itself
		t.Fatalf("got %v", got)
	}
}
