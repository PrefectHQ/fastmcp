package fastmcp

import (
	"context"
	"testing"
)

func TestChangesMergeUntilTaken(t *testing.T) {
	t.Parallel()
	bus := newChangeBus()
	sub := bus.subscribe()
	defer sub.close()

	bus.publish(toolsChanged)
	bus.publish(promptsChanged)
	<-sub.ready()
	first := sub.take()
	second := sub.take()

	if first != toolsChanged|promptsChanged || second != 0 {
		t.Fatalf("got %b then %b", first, second)
	}
}

func TestAClosedSubscriptionRecordsNothing(t *testing.T) {
	t.Parallel()
	bus := newChangeBus()
	sub := bus.subscribe()

	sub.close()
	bus.publish(everythingChanged)

	if got := sub.take(); got != 0 {
		t.Fatalf("got %b", got)
	}
}

func TestRegistrationPublishesTheChangedList(t *testing.T) {
	t.Parallel()
	s := New("changes")
	sub := s.changes.subscribe()
	defer sub.close()
	cases := []struct {
		register func()
		want     changeSet
	}{
		{func() { AddTool(s, "t", func(context.Context, struct{}) (string, error) { return "", nil }) }, toolsChanged},
		{func() { AddPrompt(s, "p", func(context.Context, struct{}) (string, error) { return "", nil }) }, promptsChanged},
		{func() { AddResource(s, "test://r", func(context.Context) (string, error) { return "", nil }) }, resourcesChanged},
		{func() {
			AddResourceTemplate(s, "test://{id}", func(context.Context, struct {
				ID string `json:"id"`
			},
			) (string, error) {
				return "", nil
			})
		}, resourcesChanged},
		{func() { s.AddProvider(BaseProvider{}) }, everythingChanged},
	}
	for _, tc := range cases {
		tc.register()
		<-sub.ready()
		if got := sub.take(); got != tc.want {
			t.Fatalf("got %b, want %b", got, tc.want)
		}
	}
}

func TestAContentUpdateKeepsListSubscriptionsQuiet(t *testing.T) {
	t.Parallel()
	s := New("resource")
	sub := s.changes.subscribe()
	defer sub.close()
	if err := s.NotifyResourceUpdated(t.Context(), "data://count"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sub.ready():
		t.Fatal("resource update signaled a list change")
	default:
	}
}
