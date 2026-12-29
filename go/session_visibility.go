package fastmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// callerRulesTTL is how long a caller's visibility rules last after they
// last changed: Python FastMCP's _STATE_TTL_SECONDS.
const callerRulesTTL = 24 * time.Hour

// errNoCaller is the error for a rule change by a request that has no
// caller to keep rules for.
var errNoCaller = errors.New("fastmcp: visibility rules for one caller need a caller, and this " +
	"request has none: it has no access token, and it did not arrive over stdio or in memory, " +
	"where every client of the server is one caller; add authentication to the server to keep " +
	"rules for each user")

// errRulesUnreadable is what the client gets for a request whose
// caller's rules cannot be read, as Python FastMCP answers one: the
// request fails rather than serving what the caller may have disabled.
var errRulesUnreadable = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Internal server error"}

// EnableComponents enables the components m matches for the caller of
// the request in ctx alone, as Python FastMCP's ctx.enable_components
// does. Its rules apply after the server's own [Server.Enable] and
// [Server.Disable], so they override them, and in the order the caller
// added them. They apply to the components of the server whose handler
// calls EnableComponents, and of the servers mounted on it.
//
// The caller is the access token's client ID, issuer, and subject. A
// request without a token over stdio or in memory keeps rules that every
// client of the server over stdio and in memory shares, as in Python. Any
// other request without a token, such as one over HTTP, has no caller to
// keep rules for, and EnableComponents returns an error. Rules are kept in
// the server's session store (see [WithSessionStore]), in Python FastMCP's
// layout, and expire a day after the caller last changed them.
//
// A rule identical to one the caller already has replaces it, and a
// caller has at most the number of rules [WithMaxCallerRules] allows.
// While the caller's rules cannot be read, its requests fail.
//
// Clients listening for list changes as that caller hear that the lists
// changed, when they did. EnableComponents returns an error when m names a
// kind of component that does not exist, the caller has as many rules as
// it may, the store fails, or ctx is not in a request.
func EnableComponents(ctx context.Context, m Match) error { return addCallerRule(ctx, true, m) }

// DisableComponents disables the components m matches for the caller of
// the request in ctx alone, as Python FastMCP's ctx.disable_components
// does. A component disabled for the caller is served to it as if it were
// not registered, as [Server.Disable] describes. Otherwise it works as
// [EnableComponents] does.
func DisableComponents(ctx context.Context, m Match) error { return addCallerRule(ctx, false, m) }

// ResetVisibility removes every visibility rule of the caller of the
// request in ctx, so it sees what the server's own rules show, as Python
// FastMCP's ctx.reset_visibility does. It returns what
// [EnableComponents] returns when there is no caller, the store fails, or
// ctx is not in a request.
//
// It writes no rules without reading the ones stored, as Python's does, so
// it clears rules that cannot be read.
func ResetVisibility(ctx context.Context) error {
	return changeCallerRules(ctx, everythingChanged, nil)
}

// addCallerRule appends a rule that marks what m matches with enabled to
// the caller's rules, in place of an identical one. Rules apply in order
// and the last that matches a component decides, so an identical rule
// earlier in the list never decides anything.
func addCallerRule(ctx context.Context, enabled bool, m Match) error {
	for _, kind := range m.Components {
		if !slices.Contains(componentKinds, kind) {
			return fmt.Errorf(`fastmcp: %q is not a kind of component; use "tool", "resource", "template", or "prompt"`, kind)
		}
	}
	if s, err := ownerOf(ctx); err == nil {
		m.check(s)
	}
	added := recordOf(enabled, m)
	encoded := mustJSON(added)
	return changeCallerRules(ctx, changedBy(m), func(s *Server, rules []ruleRecord) ([]ruleRecord, error) {
		rules = slices.DeleteFunc(rules, func(r ruleRecord) bool { return bytes.Equal(mustJSON(r), encoded) })
		if limit := s.sessions.maxCallerRules(); limit > 0 && len(rules) >= limit {
			return nil, fmt.Errorf("fastmcp: the caller has %d visibility rules, the most the server allows (see WithMaxCallerRules)", len(rules))
		}
		return append(rules, added), nil
	})
}

// changedBy returns the lists that a rule for m can change.
func changedBy(m Match) changeSet {
	if len(m.Components) == 0 {
		return everythingChanged
	}
	var set changeSet
	for _, kind := range m.Components {
		set |= kindChanges[kind]
	}
	return set
}

// kindChanges maps each kind a Match names to the list its components
// appear in.
var kindChanges = map[string]changeSet{
	"tool": toolsChanged, "resource": resourcesChanged, "template": resourcesChanged, "prompt": promptsChanged,
}

// changeCallerRules replaces the caller's rules with what change returns
// for them, or with no rules without reading them when change is nil, and
// tells listeners the lists in set may have changed. The rest of the
// request sees the new rules.
func changeCallerRules(ctx context.Context, set changeSet, change func(*Server, []ruleRecord) ([]ruleRecord, error)) error {
	s, err := ownerOf(ctx)
	if err != nil {
		return err
	}
	key, ok := callerRulesKey(ctx)
	if !ok {
		return errNoCaller
	}
	st := s.sessionStore()
	s.sessions.rulesMu.Lock()
	defer s.sessions.rulesMu.Unlock()
	changed := []ruleRecord{}
	if change != nil {
		rules, err := loadRules(ctx, s, key)
		if err != nil {
			return err
		}
		if changed, err = change(s, rules); err != nil {
			return err
		}
	}
	if err := st.Put(ctx, stateCollection, key, mustJSON(map[string]any{"value": changed}), callerRulesTTL); err != nil {
		return err
	}
	if r, ok := requestFrom(ctx); ok && r.rules != nil {
		r.rules.set(s, rulesOf(changed))
	}
	s.changes.publish(set)
	return nil
}

// callerRulesKey returns the store key of the caller's rules, as Python
// FastMCP's _visibility_rules_key writes it, and false when the request in
// ctx has no caller: it has no token and did not arrive over stdio or in
// memory. A connection the server did not make, as a program makes by
// serving [Server.MCP] itself, has no transport the server knows of, so
// its clients cannot share the rules of the server's own stdio and
// in-memory clients.
func callerRulesKey(ctx context.Context) (string, bool) {
	if principal, ok := principalOf(ctx); ok {
		return "user:" + principalSegment(principal, true) + ":_visibility_rules", true
	}
	if transport := Transport(ctx); transport == transportStdio || transport == transportInMemory {
		return "process:_visibility_rules", true
	}
	return "", false
}

// loadRules returns the rules stored under key in s's session store.
func loadRules(ctx context.Context, s *Server, key string) ([]ruleRecord, error) {
	raw, ok, err := s.sessionStore().Get(ctx, stateCollection, key)
	if err != nil || !ok {
		return nil, err
	}
	var stored struct {
		Value []ruleRecord `json:"value"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("fastmcp: reading visibility rules: %w", err)
	}
	return stored.Value, nil
}

// readCallerRules reads the rules of the caller of the request in ctx
// from s's session store, in the order they apply.
func (s *Server) readCallerRules(ctx context.Context) ([]visibilityRule, error) {
	key, ok := callerRulesKey(ctx)
	if !ok {
		return nil, nil
	}
	records, err := loadRules(ctx, s, key)
	if err != nil {
		s.logger().Error("fastmcp: cannot read the caller's visibility rules", "error", err)
		return nil, errRulesUnreadable
	}
	return rulesOf(records), nil
}

// rulesOf returns the rules records stores.
func rulesOf(records []ruleRecord) []visibilityRule {
	rules := make([]visibilityRule, len(records))
	for i, r := range records {
		rules[i] = r.rule()
	}
	return rules
}

// hideEverything is the rule that applies in place of a caller's rules
// that cannot be read where the request cannot fail, so nothing the caller
// disabled is served.
var hideEverything = []visibilityRule{{enabled: false, match: Match{All: true}}}

// callerRules returns the rules of the caller of the request in ctx, in
// the order they apply: those the request read when it started (see
// preloadCallerRules), or else those in the store. Rules that cannot be
// read disable everything.
func (s *Server) callerRules(ctx context.Context) []visibilityRule {
	if r, ok := requestFrom(ctx); ok && r.rules != nil {
		if rules, ok := r.rules.get(s); ok {
			return rules
		}
	}
	rules, err := s.readCallerRules(ctx)
	if err != nil {
		return hideEverything
	}
	return rules
}

// preloadCallerRules reads the caller's rules for s once per request that
// consults them, a list, call, read, get, or completion, so that the
// request screens every component against one read of the store. It
// returns an error, which fails the request, when they cannot be read.
func (s *Server) preloadCallerRules(ctx context.Context, method string) error {
	r, ok := requestFrom(ctx)
	if !ok || r.rules == nil || !consultsRules(method) {
		return nil
	}
	if _, ok := r.rules.get(s); ok {
		return nil
	}
	rules, err := s.readCallerRules(ctx)
	if err != nil {
		return err
	}
	r.rules.set(s, rules)
	return nil
}

// consultsRules reports whether a request of method screens components
// against visibility rules.
func consultsRules(method string) bool {
	for _, prefix := range []string{"tools/", "resources/", "prompts/", "completion/"} {
		if strings.HasPrefix(method, prefix) {
			return true
		}
	}
	return false
}

// A callerRulesCache holds the caller's rules that one request read, for
// each server whose components it screened, since a mounted server keeps
// rules in its own store.
type callerRulesCache struct {
	mu       sync.Mutex
	byServer map[*Server][]visibilityRule
}

// newCallerRulesCache returns an empty cache, for a request that arrived
// from a client.
func newCallerRulesCache() *callerRulesCache {
	return &callerRulesCache{byServer: map[*Server][]visibilityRule{}}
}

func (c *callerRulesCache) get(s *Server) ([]visibilityRule, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rules, ok := c.byServer[s]
	return rules, ok
}

func (c *callerRulesCache) set(s *Server, rules []visibilityRule) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byServer[s] = rules
}

// forget empties the cache, so the next request that consults the rules
// reads them again.
func (c *callerRulesCache) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.byServer)
}

// A ruleRecord is a visibility rule as Python FastMCP stores it.
type ruleRecord struct {
	Enabled    bool           `json:"enabled"`
	Names      []string       `json:"names"`
	Keys       []string       `json:"keys"`
	Version    *versionRecord `json:"version"`
	Tags       []string       `json:"tags"`
	Components []string       `json:"components"`
	MatchAll   bool           `json:"match_all"`
}

// A versionRecord is a VersionSpec as Python FastMCP stores it, with null
// for a bound that is not set.
type versionRecord struct {
	GTE *string `json:"gte"`
	LT  *string `json:"lt"`
	EQ  *string `json:"eq"`
}

// recordOf returns the record of a rule that marks what m matches with
// enabled. Each list is sorted without repeats, since Python stores each
// as a set and a rule selects the same either way, so rules that differ
// only in order or repeats are identical. Empty Tags and Components are
// stored as null, as Python stores an empty set of either; empty Names
// and Keys stay empty, since an empty selection selects nothing.
func recordOf(enabled bool, m Match) ruleRecord {
	r := ruleRecord{Enabled: enabled, Names: asSet(m.Names), Keys: asSet(m.Keys), MatchAll: m.All}
	if len(m.Tags) > 0 {
		r.Tags = asSet(m.Tags)
	}
	if len(m.Components) > 0 {
		r.Components = asSet(m.Components)
	}
	if v := m.Version; v != nil {
		r.Version = &versionRecord{GTE: nonEmpty(v.GTE), LT: nonEmpty(v.LT), EQ: nonEmpty(v.EQ)}
	}
	return r
}

// rule returns the rule r records.
func (r ruleRecord) rule() visibilityRule {
	m := Match{Names: r.Names, Keys: r.Keys, Tags: r.Tags, Components: r.Components, All: r.MatchAll}
	if v := r.Version; v != nil {
		m.Version = &VersionSpec{GTE: deref(v.GTE), LT: deref(v.LT), EQ: deref(v.EQ)}
	}
	return visibilityRule{enabled: r.Enabled, match: m}
}

// asSet returns list sorted without repeats, nil when it is nil.
func asSet(list []string) []string {
	set := slices.Clone(list)
	slices.Sort(set)
	return slices.Compact(set)
}

// nonEmpty returns a pointer to s, or nil when s is empty.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// deref returns what p points to, or "" when p is nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
