package fastmcp

import (
	"context"
	"slices"
	"testing"
)

func TestRegistrationPublishesTheChangedList(t *testing.T) {
	t.Parallel()
	s := New("changes")
	var got []changeSet
	s.changes.listen(func(set changeSet) { got = append(got, set) })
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
		got = nil
		tc.register()
		if !slices.Equal(got, []changeSet{tc.want}) {
			t.Fatalf("got %b, want %b", got, tc.want)
		}
	}
}

func TestAContentUpdatePublishesNoListChange(t *testing.T) {
	t.Parallel()
	s := New("resource")
	var got changeSet
	s.changes.listen(func(set changeSet) { got |= set })
	if err := s.NotifyResourceUpdated(t.Context(), "data://count"); err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("resource update signaled a change to %b", got)
	}
}
