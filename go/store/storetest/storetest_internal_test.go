package storetest

import (
	"errors"
	"fmt"
	"runtime"
	"testing"
)

// fakeTB records failures instead of failing the real test. Like
// testing.T, its Fatalf stops the calling goroutine, so it must run off the
// test's goroutine.
type fakeTB struct {
	testing.TB
	failures []string
}

func (f *fakeTB) Helper() {}

func (f *fakeTB) Errorf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

func (f *fakeTB) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	runtime.Goexit()
}

// failures runs check with a fakeTB, off the test's goroutine, and returns
// what it reported.
func failures(t *testing.T, check func(c checker)) []string {
	t.Helper()
	tb := &fakeTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		check(checker{tb: tb})
	}()
	<-done
	return tb.failures
}

func TestMustStopsTheCheckOnAnError(t *testing.T) {
	t.Parallel()
	got := failures(t, func(c checker) {
		c.must(errors.New("broken"))
		c.tb.Errorf("must did not stop the check")
	})

	if len(got) != 1 || got[0] != "storetest: broken" {
		t.Errorf("got %q", got)
	}
}

func TestExpectReportsAFalseCondition(t *testing.T) {
	t.Parallel()
	got := failures(t, func(c checker) {
		c.expect(false, "got %d", 7)
		c.expect(true, "not reported")
	})

	if len(got) != 1 || got[0] != "storetest: got 7" {
		t.Errorf("got %q", got)
	}
}
