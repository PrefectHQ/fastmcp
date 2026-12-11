package fastmcp

import "fmt"

// DuplicateBehavior is what the server does when a tool, resource,
// resource template, prompt, or skill is registered under a name or URI
// that one of the same kind already has. Python FastMCP's on_duplicate.
type DuplicateBehavior int

const (
	// DuplicateWarn replaces the earlier component and logs a warning. It
	// is the default, as it is Python FastMCP's.
	DuplicateWarn DuplicateBehavior = iota
	// DuplicateError panics, and keeps the earlier component.
	DuplicateError
	// DuplicateReplace replaces the earlier component without a word.
	DuplicateReplace
	// DuplicateIgnore keeps the earlier component and drops the new one,
	// with its completers.
	DuplicateIgnore
)

// WithOnDuplicate sets what the server does when a component is
// registered under a name or URI that one of the same kind already has.
// The default is [DuplicateWarn]. Lists are sorted by name or URI, so a
// replacement is listed where the component it replaced was. Adds on one
// server run one at a time, so the behavior holds for concurrent adds.
func WithOnDuplicate(b DuplicateBehavior) ServerOption {
	return func(c *serverConfig) { c.onDuplicate = b }
}

// admit reports whether a component of kind may be registered under key.
// It reports false when the key is taken and the server ignores
// duplicates, and panics when the server refuses them, so a caller calls it
// before it changes anything. The caller holds s.adding until it has
// registered the key.
func (s *Server) admit(kind, key string) bool {
	if key == listChangedSentinel {
		panic(fmt.Sprintf("fastmcp: %s %q is reserved for list-changed notifications", kind, key))
	}
	if s.versioned.has(kind, key) {
		panic(fmt.Sprintf("fastmcp: %s %q: cannot add an unversioned component where versioned ones are registered", kind, key))
	}
	s.mu.Lock()
	taken := s.registered[componentKey{kind, key}]
	s.mu.Unlock()
	switch {
	case !taken:
		return true
	case s.cfg.onDuplicate == DuplicateError:
		panic(fmt.Sprintf("fastmcp: %s %q is already registered", kind, key))
	}
	return s.cfg.onDuplicate != DuplicateIgnore
}

// register records a component's key, after admit allowed it. When the
// key was already registered and the server warns on duplicates, it logs a
// warning, because the SDK replaces the earlier component without a word.
func (s *Server) register(kind, key string) {
	k := componentKey{kind, key}
	s.mu.Lock()
	duplicate := s.registered[k]
	s.registered[k] = true
	s.mu.Unlock()
	if duplicate && s.cfg.onDuplicate == DuplicateWarn {
		s.logger().Warn("fastmcp: replacing a component registered under the same key", "kind", kind, "key", key)
	}
}
