package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// nbfSkew is how far ahead of this server's clock a token's nbf may be, so
// a token from an issuer whose clock runs slightly ahead is not refused
// the moment it is issued.
const nbfSkew = 30 * time.Second

// JWTOptions configure a [JWTVerifier]. Give exactly one of PublicKey and
// JWKSURI.
type JWTOptions struct {
	// PublicKey is the PEM public key or certificate that signs tokens, or
	// for HS256, HS384, and HS512, the shared secret.
	PublicKey string
	// JWKSURI is the URL of the JSON Web Key Set that holds the signing
	// keys, which the verifier fetches and refreshes.
	JWKSURI string
	// Issuer lists the issuers a token's iss may name. Empty skips the
	// check.
	Issuer []string
	// Audience lists the audiences of which a token's aud must name at
	// least one. Empty skips the check, as in Python, so a token issued
	// for another service passes, which the MCP specification forbids:
	// NewJWTVerifier logs a warning. Set it to the server's resource URL.
	Audience []string
	// Algorithm is the one JWS algorithm tokens must use: HS256, HS384,
	// HS512, RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384, ES512,
	// EdDSA, or Ed25519. The default is RS256. A token whose alg header
	// names another algorithm is refused, which rules out alg confusion.
	Algorithm string
	// RequiredScopes are the scopes every token must grant.
	RequiredScopes []string
	// BaseURL is the server's public URL, which the resource URL in
	// protected resource metadata is built from.
	BaseURL string
	// SSRFSafe fetches the JWKS through the ssrf package: https only, no
	// private or loopback addresses, no redirects, and at most 64 KiB. Turn
	// it on when the JWKS URI comes from untrusted input, such as a client
	// metadata document.
	SSRFSafe bool
	// HTTPClient fetches the JWKS in place of a client with a 10-second
	// timeout that follows no redirects. It cannot be combined with
	// SSRFSafe.
	HTTPClient *http.Client
	// JWKSRefreshInterval is the least time between two fetches of the
	// JWKS that a token with an unknown key ID causes, failed fetches
	// included, so a flood of such tokens cannot become a flood of
	// fetches. Zero means 30 seconds, and a negative value fetches on every
	// unknown key ID.
	JWKSRefreshInterval time.Duration
	// Logger receives the warning about a missing Audience. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// A JWTVerifier verifies JWT bearer tokens signed with a static key or
// with a key from a JWKS, with the rules of Python FastMCP's JWTVerifier:
// the token's alg must be the configured algorithm, exp must not have
// passed, nbf must not be more than 30 seconds ahead, and the issuer,
// audience, and required scopes must match when they are configured. A
// token without exp does not expire. Scopes come from the scope claim, a
// space-separated string or a list, or else from scp.
type JWTVerifier struct {
	fastmcp.BaseAuthProvider
	alg      algorithm
	algName  string
	key      any
	jwks     *jwksCache
	issuer   []string
	audience []string
}

// NewJWTVerifier returns a verifier for opts, or an error when they
// conflict: neither or both of PublicKey and JWKSURI, an algorithm that is
// not supported, an HS* algorithm with a JWKS or with a public key, a key
// that does not parse, or HTTPClient with SSRFSafe.
func NewJWTVerifier(opts JWTOptions) (*JWTVerifier, error) {
	switch {
	case opts.PublicKey == "" && opts.JWKSURI == "":
		return nil, errors.New("auth: either PublicKey or JWKSURI must be provided")
	case opts.PublicKey != "" && opts.JWKSURI != "":
		return nil, errors.New("auth: provide either PublicKey or JWKSURI, not both")
	case opts.JWKSURI != "" && opts.SSRFSafe && opts.HTTPClient != nil:
		return nil, errors.New("auth: HTTPClient cannot be used with SSRFSafe, which needs its own hardened transport")
	}
	name := opts.Algorithm
	if name == "" {
		name = "RS256"
	}
	alg, ok := algorithms[name]
	if !ok {
		return nil, fmt.Errorf("auth: unsupported algorithm: %s", name)
	}
	if alg.kty == "oct" && opts.JWKSURI != "" {
		return nil, errors.New("auth: symmetric HS* algorithms cannot be used with JWKSURI; configure a shared secret with PublicKey instead")
	}
	if alg.kty == "oct" && slices.ContainsFunc(pemMarkers, func(m string) bool { return strings.Contains(opts.PublicKey, m) }) {
		return nil, errors.New("auth: symmetric HS* algorithms require a shared secret, not a public key")
	}
	if len(opts.Audience) == 0 {
		logger := opts.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("JWTVerifier has no Audience, so it accepts tokens issued for any resource; " +
			"the MCP authorization specification says a server MUST reject tokens that do not name it in the audience claim. " +
			"Set JWTOptions.Audience to the server's resource URL.")
	}
	v := &JWTVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: opts.BaseURL, Scopes: opts.RequiredScopes},
		alg:              alg,
		algName:          name,
		issuer:           opts.Issuer,
		audience:         opts.Audience,
	}
	if opts.JWKSURI != "" {
		v.jwks = newJWKSCache(opts, alg.kty)
		return v, nil
	}
	key, err := staticKey(alg, opts.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("auth: the public key for %s does not parse: %w", name, err)
	}
	v.key = key
	return v, nil
}

// invalid returns an error that wraps fastmcp.ErrInvalidToken with why a
// token was refused.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", fastmcp.ErrInvalidToken, fmt.Sprintf(format, args...))
}

// VerifyToken verifies token. Every refusal wraps [fastmcp.ErrInvalidToken],
// including a JWKS that cannot be fetched, as in Python.
func (v *JWTVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	jws, err := parseJWS(token)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if jws.header["alg"] != v.algName {
		return nil, invalid("the token's algorithm %v is not %s", jws.header["alg"], v.algName)
	}
	key := v.key
	if v.jwks != nil {
		kid, _ := jws.header["kid"].(string)
		if key, err = v.jwks.key(ctx, kid); err != nil {
			return nil, invalid("%v", err)
		}
	}
	if err = v.alg.method.Verify(jws.signingInput, jws.signature, key); err != nil {
		return nil, invalid("the signature does not verify: %v", err)
	}
	claims, err := decodeObject(jws.payload)
	if err != nil {
		return nil, invalid("the claims are not a JSON object: %v", err)
	}
	return v.check(claims, token)
}

// check applies Python's claim rules in Python's order.
func (v *JWTVerifier) check(claims map[string]any, token string) (*fastmcp.VerifiedToken, error) {
	now := float64(time.Now().UnixNano()) / 1e9
	exp, hasExp := claims["exp"], claims["exp"] != nil
	if hasExp {
		n, ok := number(exp)
		if !ok || n < now {
			return nil, invalid("the token has expired")
		}
	}
	if nbf := claims["nbf"]; nbf != nil {
		n, ok := number(nbf)
		if !ok || n > now+nbfSkew.Seconds() {
			return nil, invalid("the token is not valid yet")
		}
	}
	if len(v.issuer) > 0 && !slices.Contains(v.issuer, stringClaim(claims["iss"])) {
		return nil, invalid("the issuer %v is not accepted", claims["iss"])
	}
	if len(v.audience) > 0 && !audienceMatches(claims["aud"], v.audience) {
		return nil, invalid("the audience %v is not accepted", claims["aud"])
	}
	scopes, ok := extractScopes(claims)
	if !ok {
		return nil, invalid("the token's scopes are not strings")
	}
	for _, scope := range v.Scopes {
		if !slices.Contains(scopes, scope) {
			return nil, invalid("the token lacks the required scope %q", scope)
		}
	}
	subject, ok := claims["sub"].(string)
	if claims["sub"] != nil && !ok {
		return nil, invalid("the token's sub is not a string")
	}
	client, err := clientID(claims)
	if err != nil {
		return nil, err
	}
	result := &fastmcp.VerifiedToken{
		Token:    token,
		ClientID: client,
		Scopes:   scopes,
		Subject:  subject,
		Claims:   claims,
	}
	if hasExp {
		n, _ := number(exp)
		result.ExpiresAt = unixTime(n)
	}
	return result, nil
}

// maxUnixSeconds is the latest expiry a token may have, about 146 billion
// years ahead: a float64 beyond int64 does not convert to one, and
// time.Unix overflows into the past near math.MaxInt64.
const maxUnixSeconds = 1 << 62

// unixTime returns the time n seconds after the Unix epoch, truncated to
// the second as Python's int(exp) is, with a later exp read as
// maxUnixSeconds, so that a far future expiry stays one.
func unixTime(n float64) time.Time {
	return time.Unix(int64(math.Trunc(min(n, maxUnixSeconds))), 0)
}

// number returns a numeric claim as Python compares it: a JSON number, or
// a boolean as 0 or 1.
func number(value any) (float64, bool) {
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// stringClaim returns a claim that is a string, or a value no configured
// string equals.
func stringClaim(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return "\x00not a string"
}

// audienceMatches reports whether aud, a string or a list, names one of
// the accepted audiences.
func audienceMatches(aud any, accepted []string) bool {
	if list, ok := aud.([]any); ok {
		return slices.ContainsFunc(list, func(item any) bool { return slices.Contains(accepted, stringClaim(item)) })
	}
	return slices.Contains(accepted, stringClaim(aud))
}

// extractScopes reads the scope claim, or else scp, each a space-separated
// string or a list of strings, and false when the list holds anything
// else. A claim of another type is skipped, as Python skips it.
func extractScopes(claims map[string]any) ([]string, bool) {
	for _, name := range []string{"scope", "scp"} {
		switch value := claims[name].(type) {
		case string:
			return pythonFields(value), true
		case []any:
			scopes := make([]string, 0, len(value))
			for _, item := range value {
				s, ok := item.(string)
				if !ok {
					return nil, false
				}
				scopes = append(scopes, s)
			}
			return scopes, true
		}
	}
	return []string{}, true
}

// clientID returns the first of client_id, azp, and sub that Python counts
// as true, written as Python's str writes it, or "unknown". It refuses a
// list or an object there, which Python would write with its repr.
func clientID(claims map[string]any) (string, error) {
	for _, name := range []string{"client_id", "azp", "sub"} {
		s, ok, err := pythonStr(claims[name])
		if err != nil {
			return "", invalid("the token's %s is a %s", name, err)
		}
		if ok {
			return s, nil
		}
	}
	return "unknown", nil
}

// pythonStr returns a claim as Python's str writes it, and false for a
// value Python counts as false: absent, null, empty, zero, or false.
func pythonStr(value any) (string, bool, error) {
	if !pythonTruthy(value) {
		return "", false, nil
	}
	s, err := pythonText(value)
	return s, true, err
}

// pythonText returns a JSON value as Python's str writes it. It refuses a
// list or an object that is not empty, which Python writes with its repr.
func pythonText(value any) (string, error) {
	switch v := value.(type) {
	case nil:
		return "None", nil
	case bool:
		return map[bool]string{true: "True", false: "False"}[v], nil
	case string:
		return v, nil
	case json.Number:
		if !strings.ContainsAny(string(v), ".eE") {
			return string(v), nil
		}
		f, _ := v.Float64()
		return pythonFloat(f), nil
	case []any:
		if len(v) > 0 {
			return "", errors.New("list")
		}
		return "[]", nil
	}
	if object, _ := value.(map[string]any); len(object) > 0 {
		return "", errors.New("object")
	}
	return "{}", nil
}

// pythonTruthy reports whether Python counts a JSON value as true.
func pythonTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// pythonFields splits s on whitespace as Python's str.split does, which
// also splits on the ASCII separators U+001C to U+001F.
func pythonFields(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f })
}

// pythonFloat returns f as Python's repr writes a float: the shortest form
// that reads back, with ".0" on a whole number below 1e16 and an exponent
// with a sign and at least two digits above.
func pythonFloat(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e16 {
		return fmt.Sprintf("%.1f", f)
	}
	return pythonExponent(fmt.Sprintf("%v", f))
}

// pythonExponent rewrites Go's exponent form, such as 1e+16 or 1.5e-07,
// in Python's, which keeps at least two exponent digits.
func pythonExponent(s string) string {
	mantissa, exponent, found := strings.Cut(s, "e")
	if !found {
		return s
	}
	sign, digits := exponent[:1], strings.TrimLeft(exponent[1:], "0")
	if len(digits) < 2 {
		digits = strings.Repeat("0", 2-len(digits)) + digits
	}
	return mantissa + "e" + sign + digits
}
