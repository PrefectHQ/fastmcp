package middleware

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

// alwaysAllow is a limiter that has no state.
type alwaysAllow struct{}

func (alwaysAllow) allow(time.Time) bool { return true }

func TestLimiterCacheDropsClientsOnceTheyAreIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newLimiterCache(time.Minute, func(time.Time) limiter { return alwaysAllow{} })
		c.allow("ann")
		time.Sleep(30 * time.Second)
		c.allow("bob")
		time.Sleep(45 * time.Second)

		c.allow("cy")

		if _, ok := c.entries["ann"]; ok {
			t.Error("ann was idle for 75 seconds and is still cached")
		}
		if _, ok := c.entries["bob"]; !ok {
			t.Error("bob was idle for 45 seconds and was dropped")
		}
	})
}

func TestLimiterCacheKeepsAClientThatKeepsComingBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newLimiterCache(time.Minute, func(time.Time) limiter { return alwaysAllow{} })
		for range 4 {
			c.allow("ann")
			c.allow("bob")
			time.Sleep(40 * time.Second)
			c.allow("ann")
		}

		if _, ok := c.entries["ann"]; !ok {
			t.Error("ann was dropped while she was active")
		}
	})
}

func TestLimiterCacheDropsAtMostSixtyFourClientsPerRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newLimiterCache(time.Minute, func(time.Time) limiter { return alwaysAllow{} })
		for i := range 100 {
			c.allow(strconv.Itoa(i))
		}
		time.Sleep(2 * time.Minute)

		c.allow("new")

		if got := len(c.entries); got != 100-64+1 {
			t.Errorf("%d clients cached, want 37", got)
		}
	})
}
