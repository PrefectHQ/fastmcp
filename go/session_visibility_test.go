package fastmcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/store"
)

// addRuleTool adds a tool that runs change on the caller's rules and
// answers "done".
func addRuleTool(s *fastmcp.Server, name string, change func(context.Context) error) {
	fastmcp.AddTool(s, name, func(ctx context.Context, _ struct{}) (string, error) {
		return "done", change(ctx)
	})
}

func hideSecrets(ctx context.Context) error {
	return fastmcp.DisableComponents(ctx, fastmcp.Match{Tags: []string{"internal"}})
}

func showSecrets(ctx context.Context) error {
	return fastmcp.EnableComponents(ctx, fastmcp.Match{Tags: []string{"internal"}})
}

// callerRulesServer is disabledServer with tools that hide and show its
// secret components for the caller, after disable has run.
func callerRulesServer(disable func(*fastmcp.Server)) *fastmcp.Server {
	return disabledServer(func(s *fastmcp.Server) {
		addRuleTool(s, "hide", hideSecrets)
		addRuleTool(s, "show", showSecrets)
		addRuleTool(s, "reset", fastmcp.ResetVisibility)
		disable(s)
	})
}

func noRules(*fastmcp.Server) {}

func TestAComponentACallerDisabledAnswersItAsOneThatIsNotServed(t *testing.T) {
	t.Parallel()
	for name, probe := range probes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := callerRulesServer(noRules)
			sessionCall(t, connectAs(t, s, "alice"), "hide", struct{}{})

			hidden := probe(t.Context(), connectAs(t, s, "alice"))
			absent := probe(t.Context(), connectAs(t, publicServer(), "alice"))
			others := probe(t.Context(), connectAs(t, s, "bob"))

			if hidden != absent || !strings.HasPrefix(hidden, "error: ") || strings.HasPrefix(others, "error: ") {
				t.Fatalf("hidden: %s\nabsent: %s\nanother caller: %s", hidden, absent, others)
			}
		})
	}
}

func TestACallersRulesOverrideTheServersAndApplyToItAlone(t *testing.T) {
	t.Parallel()
	s := callerRulesServer(func(s *fastmcp.Server) { s.Disable(fastmcp.Match{Tags: []string{"internal"}}) })
	sessionCall(t, connectAs(t, s, "alice"), "show", struct{}{})

	alice := listed(t, connectAs(t, s, "alice"))
	bob := listed(t, connectAs(t, s, "bob"))

	if !slicesContain(alice, "tool secret") || !slicesContain(alice, "prompt secret") || slicesContain(bob, "tool secret") {
		t.Fatalf("alice: %q\nbob: %q", alice, bob)
	}
}

func TestResettingACallersRulesRestoresTheServers(t *testing.T) {
	t.Parallel()
	s := callerRulesServer(func(s *fastmcp.Server) { s.Disable(fastmcp.Match{Tags: []string{"internal"}}) })
	alice := connectAs(t, s, "alice")
	sessionCall(t, alice, "show", struct{}{})
	sessionCall(t, alice, "reset", struct{}{})

	if got := sessionCall(t, alice, "secret", struct{}{}); !strings.Contains(got, `unknown tool "secret"`) {
		t.Fatalf("got %s", got)
	}
}

func TestACallerRuleNeedsACaller(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		connect func(*testing.T, *fastmcp.Server) *mcp.ClientSession
		want    string
	}{
		"over HTTP without a token": {
			func(t *testing.T, s *fastmcp.Server) *mcp.ClientSession {
				t.Helper()
				return connectAs(t, s, "")
			},
			"error: Error calling tool 'hide': fastmcp: visibility rules for one caller need a caller",
		},
		"in memory, where the client is the only one": {
			func(t *testing.T, s *fastmcp.Server) *mcp.ClientSession {
				t.Helper()
				return fastmcptest.Connect(t, s).Session()
			},
			"done",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := callerRulesServer(noRules)
			cs := c.connect(t, s)

			if got := sessionCall(t, cs, "hide", struct{}{}); !strings.HasPrefix(got, c.want) {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestACallerRuleForAnUnknownKindFails(t *testing.T) {
	t.Parallel()
	s := callerRulesServer(noRules)
	addRuleTool(s, "bad", func(ctx context.Context) error {
		return fastmcp.EnableComponents(ctx, fastmcp.Match{Components: []string{"widget"}})
	})

	if got := sessionCall(t, connectAs(t, s, "alice"), "bad", struct{}{}); !strings.Contains(got, `"widget" is not a kind of component`) {
		t.Fatalf("got %s", got)
	}
}

func TestACallersRulesAreStoredAsPythonStoresThem(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	s := fastmcp.New("rules", withTestStateKey(), quiet(), fastmcp.WithSessionStore(mem))
	addRuleTool(s, "rules", func(ctx context.Context) error {
		_ = fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"a"}, Components: []string{"tool"}})
		return fastmcp.EnableComponents(ctx, fastmcp.Match{Keys: []string{}, Version: &fastmcp.VersionSpec{GTE: "2"}, Tags: []string{"x"}, All: true})
	})
	sessionCall(t, connectAs(t, s, "alice"), "rules", struct{}{})
	key := strings.Replace(pythonSessionKey("alice", "_visibility_rules"), "session:", "user:", 1)

	raw, _, _ := mem.Get(t.Context(), "fastmcp_state", key)

	want := `{"value":[` +
		`{"enabled":false,"names":["a"],"keys":null,"version":null,"tags":null,"components":["tool"],"match_all":false},` +
		`{"enabled":true,"names":null,"keys":[],"version":{"gte":"2","lt":null,"eq":null},"tags":["x"],"components":null,"match_all":true}]}`
	if string(raw) != want {
		t.Fatalf("got %s", raw)
	}
}

// TestAListenerHearsOfItsOwnCallersRules has alice hide the secret tool,
// then adds a prompt anyone may see. Notifications on one stream arrive
// in order, so the first a listener hears shows whether it heard of the
// tool.
func TestAListenerHearsOfItsOwnCallersRules(t *testing.T) {
	t.Parallel()
	s := callerRulesServer(noRules)
	addRuleTool(s, "hide_tool", func(ctx context.Context) error {
		return fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"secret"}, Components: []string{"tool"}})
	})
	sent := listChangesSent(s)
	alice := listenAs(t, s, "alice")
	bob := listenAs(t, s, "bob")

	sessionCall(t, connectAs(t, s, "alice"), "hide_tool", struct{}{})
	<-sent
	<-sent
	fastmcp.AddPrompt(s, "another", helloPrompt)
	<-sent
	<-sent

	if a, b := <-alice, <-bob; a != "tools" || b != "prompts" {
		t.Fatalf("alice heard %q first, bob %q", a, b)
	}
}

func TestAToolACallerDisabledAnswersEveryHeaderCheckAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	header := http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"}, "Authorization": {"Bearer alice"}}
	absent := fastmcp.New("web", withTestStateKey(), quiet())
	absentWeb := httptest.NewServer(absent.Handler(fastmcp.Auth(scopeTokens{})))
	t.Cleanup(absentWeb.Close)
	s := fastmcp.New("web", withTestStateKey(), quiet())
	addDirectDeploy(s)
	addRuleTool(s, "hide_deploy", func(ctx context.Context) error {
		return fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"deploy"}})
	})
	web := httptest.NewServer(s.Handler(fastmcp.Auth(scopeTokens{})))
	t.Cleanup(web.Close)
	sessionCall(t, connectAs(t, s, "alice"), "hide_deploy", struct{}{})

	if got, want := postCall(t, web.URL, deployCall, header), postCall(t, absentWeb.URL, deployCall, header); got != want {
		t.Fatalf("hidden: %s\nabsent: %s", got, want)
	}
}

// TestAMountedServersCallerRulesApplyInsideIt follows Python FastMCP's
// test_child_rules_stay_isolated_and_reset: a rule a mounted server's tool
// adds applies to that server's components, not to a sibling's, and a
// rule the parent's tool adds applies on top of the child's.
func TestAMountedServersCallerRulesApplyInsideIt(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child", withTestStateKey(), quiet())
	fastmcp.AddTool(child, "premium", hello, fastmcp.Tags("premium"))
	addRuleTool(child, "unlock", func(ctx context.Context) error {
		return fastmcp.EnableComponents(ctx, fastmcp.Match{Tags: []string{"premium"}})
	})
	child.Disable(fastmcp.Match{Tags: []string{"premium"}})
	sibling := fastmcp.New("sibling", withTestStateKey(), quiet())
	fastmcp.AddTool(sibling, "premium", hello, fastmcp.Tags("premium"))
	sibling.Disable(fastmcp.Match{Tags: []string{"premium"}})
	parent := fastmcp.New("parent", withTestStateKey(), quiet())
	parent.Mount(child, fastmcp.WithNamespace("child"))
	parent.Mount(sibling, fastmcp.WithNamespace("sibling"))
	addRuleTool(parent, "parent_rule", func(ctx context.Context) error {
		return fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"child_premium"}})
	})
	alice := connectAs(t, parent, "alice")

	unlock := sessionCall(t, alice, "child_unlock", struct{}{})
	unlocked := sessionCall(t, alice, "child_premium", struct{}{})
	sib := sessionCall(t, alice, "sibling_premium", struct{}{})
	other := sessionCall(t, connectAs(t, parent, "bob"), "child_premium", struct{}{})
	sessionCall(t, alice, "parent_rule", struct{}{})
	overridden := sessionCall(t, alice, "child_premium", struct{}{})

	got := strings.Join([]string{unlock, unlocked, sib, other, overridden}, "\n")
	want := regexp.MustCompile(`^done\nhello\n.*unknown tool "sibling_premium".*\n.*unknown tool "child_premium".*\n.*unknown tool "child_premium"`)
	if !want.MatchString(got) {
		t.Fatalf("got\n%s", got)
	}
}

// selections are the rules a selection test adds: the report tool's tag
// with a selection by name or key that is left out, empty, matches
// report, or does not.
var selections = map[string]fastmcp.Match{
	"omitted":           {Tags: []string{"finance"}},
	"empty names":       {Tags: []string{"finance"}, Names: []string{}},
	"matching names":    {Tags: []string{"finance"}, Names: []string{"report"}},
	"nonmatching names": {Tags: []string{"finance"}, Names: []string{"other"}},
	"empty keys":        {Tags: []string{"finance"}, Keys: []string{}},
	"matching keys":     {Tags: []string{"finance"}, Keys: []string{"tool:report@"}},
	"nonmatching keys":  {Tags: []string{"finance"}, Keys: []string{"tool:other@"}},
}

// serverRules applies a selection to the server as Python's test does:
// to enable, the tag is disabled and the selection enabled; to disable,
// the selection is disabled.
var serverRules = map[bool]func(*fastmcp.Server, fastmcp.Match){
	true: func(s *fastmcp.Server, m fastmcp.Match) {
		s.Disable(fastmcp.Match{Tags: []string{"finance"}})
		s.Enable(m)
	},
	false: func(s *fastmcp.Server, m fastmcp.Match) { s.Disable(m) },
}

// callerRules applies a selection to the caller the same way, the tag's
// disabling staying on the server.
var callerRules = map[bool]func(*fastmcp.Server, fastmcp.Match){
	true: func(s *fastmcp.Server, m fastmcp.Match) {
		s.Disable(fastmcp.Match{Tags: []string{"finance"}})
		addRuleTool(s, "update_visibility", func(ctx context.Context) error { return fastmcp.EnableComponents(ctx, m) })
	},
	false: func(s *fastmcp.Server, m fastmcp.Match) {
		addRuleTool(s, "update_visibility", func(ctx context.Context) error { return fastmcp.DisableComponents(ctx, m) })
	},
}

// TestACallersSelectionMatchesTheServers follows Python FastMCP's
// test_session_selection_matches_global_selection: a caller's rule shows
// the same tools, in the same request that adds it, as the same rule on
// the server.
func TestACallersSelectionMatchesTheServers(t *testing.T) {
	t.Parallel()
	for name, m := range selections {
		for _, enabled := range []bool{false, true} {
			t.Run(name+"/enabled="+strconv.FormatBool(enabled), func(t *testing.T) {
				t.Parallel()
				server, caller := selectionServer(), selectionServer()
				serverRules[enabled](server, m)
				callerRules[enabled](caller, m)
				sessionCall(t, connectAs(t, caller, "alice"), "update_visibility", struct{}{})

				got := sessionCall(t, connectAs(t, caller, "alice"), "list", struct{}{})
				want := sessionCall(t, connectAs(t, server, "alice"), "list", struct{}{})

				if got != want {
					t.Fatalf("caller: %q, server: %q", got, want)
				}
			})
		}
	}
}

// selectionServer is a server with a report tool tagged finance and a
// list tool that lists, in process, whether the caller sees report.
func selectionServer() *fastmcp.Server {
	s := fastmcp.New("Selection", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "report", hello, fastmcp.Tags("finance"))
	fastmcp.AddTool(s, "list", func(ctx context.Context, _ struct{}) (string, error) {
		tools, err := fastmcp.ListTools(ctx)
		names := []string{}
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		return strconv.FormatBool(slices.Contains(names, "report")), err
	})
	return s
}
