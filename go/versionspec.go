package fastmcp

import (
	"strings"
	"unicode"
)

// VersionSpec selects component versions, Python FastMCP's VersionSpec.
// Empty fields are unset, and the zero VersionSpec matches every version.
//
// Versions compare as CompareVersions orders them: a leading "v" is
// ignored, PEP 440 versions compare by PEP 440 rules, so EQ "1.0" matches
// "1" and "v1.0.0", and any other string compares by its exact text.
type VersionSpec struct {
	// GTE, when set, matches only versions >= GTE.
	GTE string
	// LT, when set, matches only versions < LT.
	LT string
	// EQ, when set, matches only this version, and GTE and LT are ignored.
	EQ string

	// impossible marks the spec intersect returns when two specs share no
	// version. Python sets eq="__impossible__" instead, which a component
	// really versioned "__impossible__" would match.
	impossible bool
}

// Matches reports whether version matches the spec. An unversioned
// component, version "", matches every spec, as Python's matches(version)
// does with its default match_none=True.
func (v VersionSpec) Matches(version string) bool {
	return version == "" || v.matchesVersioned(version)
}

// matchesVersioned is Python's matches(version, match_none=False): an
// unversioned component matches no spec, so a rule scoped to versions
// leaves unversioned components alone.
func (v VersionSpec) matchesVersioned(version string) bool {
	if version == "" || v.impossible {
		return false
	}
	key := parseVersionKey(version)
	if v.EQ != "" {
		return key.compare(parseVersionKey(v.EQ)) == 0
	}
	if v.GTE != "" && key.compare(parseVersionKey(v.GTE)) < 0 {
		return false
	}
	return v.LT == "" || key.compare(parseVersionKey(v.LT)) < 0
}

// isZero reports whether the spec sets no constraint at all.
func (v VersionSpec) isZero() bool {
	return v == VersionSpec{}
}

// intersect returns a spec that matches only versions both v and other
// match. An exact version outside the other spec's range gives a spec that
// matches no versioned component.
func (v VersionSpec) intersect(other VersionSpec) VersionSpec {
	switch {
	case other.isZero():
		return v
	case v.impossible:
		return v
	case other.impossible:
		return other
	case v.EQ != "":
		if other.Matches(v.EQ) {
			return v
		}
		return VersionSpec{impossible: true}
	case other.EQ != "":
		if v.Matches(other.EQ) {
			return other
		}
		return VersionSpec{impossible: true}
	}
	return VersionSpec{GTE: maxVersion(v.GTE, other.GTE), LT: minVersion(v.LT, other.LT)}
}

// maxVersion returns the greater of two versions, "" meaning unset, and a
// when the two compare equal.
func maxVersion(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	if CompareVersions(a, b) >= 0 {
		return a
	}
	return b
}

// minVersion returns the lesser of two versions, "" meaning unset, and a
// when the two compare equal.
func minVersion(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	if CompareVersions(a, b) <= 0 {
		return a
	}
	return b
}

// CompareVersions returns -1, 0, or 1 as a sorts before, equal to, or after
// b. The unversioned version "" sorts lowest. A version that, after any
// leading "v"s are removed, parses as PEP 440 sorts by PEP 440 rules, so
// "1.9" < "1.10" and "1.0" equals "1". Any other string sorts after every
// PEP 440 version and compares with other strings by its text, and a PEP
// 440 version never equals such a string.
func CompareVersions(a, b string) int {
	return parseVersionKey(a).compare(parseVersionKey(b))
}

// compareVersionSort compares as CompareVersions does, then by the raw
// strings, Python's version_sort_key. Two PEP 440 spellings of one version,
// like "1" and "1.0", then sort the same way whatever order they were
// registered in, so picking the highest version is deterministic.
func compareVersionSort(a, b string) int {
	if c := CompareVersions(a, b); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// versionKind orders the three kinds of version: unversioned sorts lowest,
// and every PEP 440 version sorts before every plain string.
type versionKind int

const (
	versionNone versionKind = iota
	versionPEP440
	versionString
)

// versionKey is Python FastMCP's VersionKey: a version parsed for
// comparison.
type versionKey struct {
	kind versionKind
	pep  pep440
	raw  string
}

// parseVersionKey strips every leading "v", as Python's lstrip("v") does,
// and parses the rest as PEP 440, keeping the original string when it does
// not parse.
func parseVersionKey(version string) versionKey {
	if version == "" {
		return versionKey{kind: versionNone}
	}
	if p, ok := parsePEP440(strings.TrimLeft(version, "v")); ok {
		return versionKey{kind: versionPEP440, pep: p}
	}
	return versionKey{kind: versionString, raw: version}
}

func (k versionKey) compare(o versionKey) int {
	if k.kind != o.kind {
		return cmpInt(int(k.kind), int(o.kind))
	}
	switch k.kind {
	case versionPEP440:
		return k.pep.compare(o.pep)
	case versionString:
		// Go compares strings by bytes and Python by code points. The two
		// orders agree on valid UTF-8, the only text a Python str holds.
		return strings.Compare(k.raw, o.raw)
	case versionNone:
	}
	return 0
}

// pep440 is the comparison key packaging builds for a Version (_cmpkey).
// Every number is a string of ASCII digits with leading zeros removed, so
// zero is "" and numbers of any size compare exactly, as Python's ints do.
type pep440 struct {
	epoch string
	// release has its trailing zeros removed, so "1.0.0" equals "1".
	release []string
	// The ranks order the suffixes. preRank is -1 for a dev release with no
	// pre or post segment, 0, 1, or 2 for a, b, or rc, and 3 for none;
	// postRank is 1 with a post segment and 0 without; devRank is 0 with a
	// dev segment and 1 without.
	preRank, postRank, devRank int
	preN, postN, devN          string
	// local is nil when the version has no local segment.
	local []localPart
}

// localPart is one dot-separated part of a local version label: a number
// when every character is a digit, otherwise lowercased text.
type localPart struct {
	isNum bool
	text  string
}

func (p pep440) compare(o pep440) int {
	if c := cmpNum(p.epoch, o.epoch); c != 0 {
		return c
	}
	if c := cmpSlices(p.release, o.release, cmpNum); c != 0 {
		return c
	}
	suffix := [...]int{
		cmpInt(p.preRank, o.preRank), cmpNum(p.preN, o.preN),
		cmpInt(p.postRank, o.postRank), cmpNum(p.postN, o.postN),
		cmpInt(p.devRank, o.devRank), cmpNum(p.devN, o.devN),
	}
	for _, c := range suffix {
		if c != 0 {
			return c
		}
	}
	if (p.local == nil) != (o.local == nil) {
		// A version without a local label sorts before one with it.
		if p.local == nil {
			return -1
		}
		return 1
	}
	return cmpSlices(p.local, o.local, cmpLocal)
}

// cmpLocal orders local parts as PEP 440 does: text sorts before numbers.
func cmpLocal(a, b localPart) int {
	switch {
	case a.isNum != b.isNum && a.isNum:
		return 1
	case a.isNum != b.isNum:
		return -1
	case a.isNum:
		return cmpNum(a.text, b.text)
	}
	return strings.Compare(a.text, b.text)
}

// cmpNum compares two digit strings without leading zeros by value.
func cmpNum(a, b string) int {
	if len(a) != len(b) {
		return cmpInt(len(a), len(b))
	}
	return strings.Compare(a, b)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// cmpSlices compares element by element, and a slice that is a prefix of
// the other sorts first, as Python tuples do.
func cmpSlices[T any](a, b []T, cmp func(T, T) int) int {
	for i := range min(len(a), len(b)) {
		if c := cmp(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmpInt(len(a), len(b))
}

// pySpace reports whether Python's str.isspace, and so the \s around
// packaging's version pattern, counts r as whitespace. Python also counts
// the separators U+001C to U+001F, which Go's unicode.IsSpace does not.
func pySpace(r rune) bool {
	return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
}

// parsePEP440 parses s as packaging 26's Version does. Its pattern folds
// case for ASCII letters only, and each optional segment in it is
// possessive: once a segment matches, the match never goes back to try it
// shorter. A left-to-right parse that takes each segment when it matches
// therefore accepts exactly the strings packaging accepts.
func parsePEP440(s string) (pep440, bool) {
	sc := versionScanner{s: strings.TrimFunc(s, pySpace)}
	var p pep440
	_, _ = sc.word("v")
	var epoch string
	if sc.try(func() bool { return sc.digits(&epoch) && sc.accept('!') }) {
		p.epoch = epoch
	}
	var part string
	if !sc.digits(&part) {
		return pep440{}, false
	}
	p.release = []string{part}
	for sc.try(func() bool { return sc.accept('.') && sc.digits(&part) }) {
		p.release = append(p.release, part)
	}
	for len(p.release) > 0 && p.release[len(p.release)-1] == "" {
		p.release = p.release[:len(p.release)-1]
	}

	pre, hasPre := "", false
	sc.try(func() bool {
		_ = sc.separator()
		pre, hasPre = sc.word("alpha", "a", "beta", "b", "preview", "pre", "c", "rc")
		return hasPre && sc.number(&p.preN)
	})
	hasPost := sc.try(func() bool { return sc.accept('-') && sc.digits(&p.postN) }) ||
		sc.try(func() bool { return sc.lettered(&p.postN, "post", "rev", "r") })
	hasDev := sc.try(func() bool { return sc.lettered(&p.devN, "dev") })
	sc.try(func() bool { return sc.accept('+') && sc.local(&p.local) })
	if sc.pos != len(sc.s) {
		return pep440{}, false
	}

	p.preRank, p.postRank, p.devRank = 3, 0, 1
	switch {
	case pre == "alpha" || pre == "a":
		p.preRank = 0
	case pre == "beta" || pre == "b":
		p.preRank = 1
	case hasPre:
		p.preRank = 2
	case !hasPost && hasDev:
		p.preRank = -1
	}
	if hasPost {
		p.postRank = 1
	}
	if hasDev {
		p.devRank = 0
	}
	return p, true
}

// versionScanner reads a version string left to right. Every byte it
// accepts is ASCII, so a string with any other character fails to parse.
type versionScanner struct {
	s   string
	pos int
}

// try runs f and rewinds to where it started when f fails.
func (sc *versionScanner) try(f func() bool) bool {
	start := sc.pos
	if f() {
		return true
	}
	sc.pos = start
	return false
}

func (sc *versionScanner) accept(c byte) bool {
	if sc.pos < len(sc.s) && sc.s[sc.pos] == c {
		sc.pos++
		return true
	}
	return false
}

// separator reads one ".", "_", or "-" if one is next, and reports whether
// it did.
func (sc *versionScanner) separator() bool {
	if sc.pos < len(sc.s) && strings.IndexByte("._-", sc.s[sc.pos]) >= 0 {
		sc.pos++
		return true
	}
	return false
}

// digits reads one or more ASCII digits into out, without leading zeros.
func (sc *versionScanner) digits(out *string) bool {
	end := sc.pos
	for end < len(sc.s) && isDigit(sc.s[end]) {
		end++
	}
	if end == sc.pos {
		return false
	}
	*out = strings.TrimLeft(sc.s[sc.pos:end], "0")
	sc.pos = end
	return true
}

// number reads an optional separator and an optional number into out; it
// always succeeds, since a missing number means 0.
func (sc *versionScanner) number(out *string) bool {
	_ = sc.separator()
	_ = sc.digits(out)
	return true
}

// lettered reads an optional separator, one of words, and an optional
// number, the shape of the post and dev segments.
func (sc *versionScanner) lettered(out *string, words ...string) bool {
	_ = sc.separator()
	_, ok := sc.word(words...)
	return ok && sc.number(out)
}

// word reads the first of words that matches next, ignoring ASCII case, as
// the alternation in packaging's pattern does.
func (sc *versionScanner) word(words ...string) (string, bool) {
	for _, w := range words {
		end := sc.pos + len(w)
		if end <= len(sc.s) && asciiEqualFold(sc.s[sc.pos:end], w) {
			sc.pos = end
			return w, true
		}
	}
	return "", false
}

// local reads a local version label: runs of ASCII letters and digits,
// joined by ".", "_", or "-".
func (sc *versionScanner) local(out *[]localPart) bool {
	var parts []localPart
	next := func() bool {
		end := sc.pos
		for end < len(sc.s) && (isDigit(sc.s[end]) || isLetter(sc.s[end])) {
			end++
		}
		if end == sc.pos {
			return false
		}
		parts = append(parts, newLocalPart(sc.s[sc.pos:end]))
		sc.pos = end
		return true
	}
	if !next() {
		return false
	}
	for sc.try(func() bool { return sc.separator() && next() }) {
		continue
	}
	*out = parts
	return true
}

// newLocalPart makes a number of a part that is all digits and lowercases
// any other part, as packaging's _parse_local_version does.
func newLocalPart(text string) localPart {
	for i := range len(text) {
		if !isDigit(text[i]) {
			return localPart{text: strings.ToLower(text)}
		}
	}
	return localPart{isNum: true, text: strings.TrimLeft(text, "0")}
}

func isDigit(c byte) bool {
	return '0' <= c && c <= '9'
}

func isLetter(c byte) bool {
	return 'a' <= c|0x20 && c|0x20 <= 'z'
}

// asciiEqualFold reports whether s equals the lowercase ASCII word w,
// ignoring ASCII case only. strings.EqualFold would also match non-ASCII
// letters like the Kelvin sign, which packaging's pattern rejects.
func asciiEqualFold(s, w string) bool {
	for i := range len(w) {
		c := s[i]
		if isLetter(c) {
			c |= 0x20
		}
		if c != w[i] {
			return false
		}
	}
	return true
}
