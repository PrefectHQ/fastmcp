package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// idJAGType is the JOSE typ an ID-JAG must carry (SEP-990 section 5.1),
// which keeps an ordinary ID token or access token from the same issuer
// from passing as one.
const idJAGType = "oauth-id-jag+jwt"

// Limits on an ID-JAG, Python FastMCP's.
const (
	// maxAssertionLifetime refuses an assertion that lasts longer, as RFC
	// 7523 recommends short-lived assertions.
	maxAssertionLifetime = 300 * time.Second
	// assertionClockSkew is how far ahead of this server's clock an
	// assertion's iat and nbf may be.
	assertionClockSkew = 30 * time.Second
	// discoveryBackoff is how long after a failed discovery of an
	// issuer's keys the proxy refuses that issuer's assertions without
	// trying again, since discovery runs before the signature is checked
	// and an attacker could otherwise make each request fetch.
	discoveryBackoff = 30 * time.Second
	// defaultIDJAGTokenExpiry is the lifetime of an access token issued
	// for an ID-JAG. There is no refresh token: the client presents a
	// fresh assertion.
	defaultIDJAGTokenExpiry = 300 * time.Second
)

// idJAGGrant marks an access token issued for an ID-JAG, in its
// fastmcp_grant claim. Such a token carries its subject and names no
// upstream grant. Python FastMCP's value.
const idJAGGrant = "id_jag"

// collectionIDJAG holds the jtis of accepted ID-JAGs, and
// collectionRevokedIDJAG the jtis of revoked tokens issued for one.
const (
	collectionIDJAG        = "mcp-id-jag-jtis"
	collectionRevokedIDJAG = "mcp-revoked-id-jag-tokens"
)

// assertionAlgorithms are the algorithms an ID-JAG may be signed with:
// asymmetric ones, since the keys come from the issuer's JWKS.
var assertionAlgorithms = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512"}

// IdentityAssertion configures a [Proxy] to accept SEP-990 identity
// assertions: an ID-JAG, a JWT in which an enterprise identity provider
// such as Okta or Entra asserts a user's identity to this server, which a
// client presents with the RFC 7523 JWT bearer grant. The proxy checks the
// assertion and issues a short-lived access token for the user it names,
// with no refresh token. It is Python FastMCP's IdentityAssertion, in
// beta there too.
type IdentityAssertion struct {
	// TrustedIssuers are the iss values an assertion may name, compared
	// exactly. Each issuer's keys come from its JWKS, which is found
	// through its OpenID Connect discovery document unless JWKSURIs names
	// it.
	TrustedIssuers []string
	// JWKSURIs names the JWKS of an issuer that publishes no discovery
	// document, keyed by issuer.
	JWKSURIs map[string]string
	// Audience is the aud an assertion must name. The default is the
	// proxy's issuer, with or without a trailing slash, which is where
	// SEP-990 says it points.
	Audience string
	// RequiredScopes are scopes the assertion must grant, in its scope or
	// scp claim.
	RequiredScopes []string
	// Algorithm is the algorithm the issuers sign with, by default RS256,
	// and Algorithms overrides it for one issuer.
	Algorithm  string
	Algorithms map[string]string
	// AccessTokenExpiry is the lifetime of the access tokens issued for
	// assertions, by default five minutes.
	AccessTokenExpiry time.Duration
	// PublicClients accepts assertions from public clients, which every
	// client registered with the proxy is. SEP-990 allows only
	// confidential clients: anyone can present a public client's ID, so
	// whoever holds a stolen assertion could redeem it. Python FastMCP
	// accepts them.
	PublicClients bool
	// HTTPClient fetches discovery documents and JWKS. Nil means a client
	// that follows no redirects.
	HTTPClient *http.Client
}

// check refuses a configuration the proxy cannot use.
func (c *IdentityAssertion) check() error {
	if len(c.TrustedIssuers) == 0 {
		return errors.New("oauth: IdentityAssertion.TrustedIssuers must not be empty")
	}
	for _, issuer := range c.TrustedIssuers {
		if strings.TrimSpace(issuer) == "" {
			return errors.New("oauth: IdentityAssertion.TrustedIssuers entries must not be blank")
		}
	}
	if c.AccessTokenExpiry < 0 {
		return errors.New("oauth: IdentityAssertion.AccessTokenExpiry must not be negative")
	}
	algorithms := []string{c.Algorithm}
	for _, a := range c.Algorithms {
		algorithms = append(algorithms, a)
	}
	for _, a := range algorithms {
		if a != "" && !slices.Contains(assertionAlgorithms, a) {
			return fmt.Errorf("oauth: unsupported identity assertion algorithm %q; trusted issuers are verified with their JWKS, so it must be one of %s", a, strings.Join(assertionAlgorithms, ", "))
		}
	}
	return nil
}

// errAssertion is the class of an assertion the proxy refuses; its text
// is logged, never sent to the client.
var errAssertion = errors.New("invalid identity assertion")

// refuse returns an error of class errAssertion.
func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errAssertion}, args...)...)
}

// assertionValidator checks ID-JAGs, Python FastMCP's
// IdentityAssertionValidator: auth.JWTVerifier checks the signature,
// issuer, audience, and expiry, and the validator adds SEP-990's typ, a
// subject, the binding to the client and the server, and a jti that is
// not replayed.
type assertionValidator struct {
	config   IdentityAssertion
	audience []string
	now      func() time.Time
	logger   *slog.Logger
	jtis     *replayCache

	issuers map[string]*assertionIssuer
}

// assertionIssuer is a trusted issuer's verifier, built once its JWKS is
// known. mu serializes discovery for the issuer.
type assertionIssuer struct {
	mu       sync.Mutex
	verifier *auth.JWTVerifier
	failedAt time.Time
}

// newAssertionValidator returns a validator whose assertions must name
// issuer as their audience unless the configuration says otherwise. Seen
// jtis are kept in s, so replicas that share it share them.
func newAssertionValidator(config IdentityAssertion, issuer string, s store.Store, now func() time.Time, logger *slog.Logger) *assertionValidator {
	v := &assertionValidator{config: config, now: now, logger: logger, issuers: map[string]*assertionIssuer{}}
	if config.Audience != "" {
		v.audience = []string{config.Audience}
	} else {
		// The metadata advertises the issuer as normalized, which can end
		// in a slash, and an identity provider may copy it or trim it.
		base := strings.TrimRight(issuer, "/")
		v.audience = []string{base, base + "/"}
	}
	for _, trusted := range config.TrustedIssuers {
		v.issuers[trusted] = &assertionIssuer{}
	}
	v.jtis = newReplayCache(nil, logger)
	v.jtis.store, v.jtis.hasStore = store.NewCollection[float64](s, collectionIDJAG), true
	return v
}

// validate checks an assertion that clientID presents to the server whose
// resource URL is resource, and returns its claims. An assertion that
// fails a check returns an error of class errAssertion; a store failure
// returns another error. The client and resource bindings are checked
// before the jti is recorded, so an assertion presented by the wrong
// client is refused without spending it for the right one.
func (v *assertionValidator) validate(ctx context.Context, assertion, clientID, resource string) (map[string]any, error) {
	header, payload, err := decodeJWTParts(assertion)
	if err != nil {
		return nil, refuse("malformed assertion: %v", err)
	}
	if header["typ"] != idJAGType {
		return nil, refuse("assertion typ must be %q, got %v", idJAGType, header["typ"])
	}
	iss, _ := payload["iss"].(string)
	trusted, ok := v.issuers[iss]
	if !ok {
		return nil, refuse("untrusted assertion issuer %q", iss)
	}
	verifier, err := v.verifier(ctx, iss, trusted)
	if err != nil {
		return nil, err
	}
	verified, err := verifier.VerifyToken(ctx, assertion)
	if err != nil {
		return nil, refuse("signature, issuer, audience, or expiry: %v", err)
	}
	claims := verified.Claims
	exp, err := v.checkTimes(claims)
	if err != nil {
		return nil, err
	}
	if sub, _ := claims["sub"].(string); sub == "" {
		return nil, refuse("assertion must include sub claim")
	}
	granted := assertionScopes(claims)
	for _, scope := range v.config.RequiredScopes {
		if !slices.Contains(granted, scope) {
			return nil, refuse("assertion missing required scope %q", scope)
		}
	}
	if claimed, _ := claims["client_id"].(string); claimed == "" || claimed != clientID {
		return nil, refuse("assertion client_id %q does not match authenticated client %q", claimed, clientID)
	}
	if claimed, _ := claims["resource"].(string); claimed == "" || canonicalResource(claimed) != canonicalResource(resource) {
		return nil, refuse("assertion resource %q does not match this server %q", claimed, resource)
	}
	jti, _ := claims["jti"].(string)
	if jti == "" {
		return nil, refuse("assertion must include a string jti claim")
	}
	if err := v.jtis.remember(ctx, iss, jti, exp, pyTime(v.now())); err != nil {
		if _, refused := errors.AsType[*ClientAssertionError](err); refused {
			return nil, refuse("%v", err)
		}
		return nil, err
	}
	v.logger.Debug("ID-JAG validated", "subject", claims["sub"], "issuer", iss)
	return claims, nil
}

// checkTimes checks an assertion's exp and iat, and returns exp. A
// signed assertion can still carry a time that is not a number, from a
// misbehaving provider.
func (v *assertionValidator) checkTimes(claims map[string]any) (float64, error) {
	now := pyTime(v.now())
	skew, lifetime := assertionClockSkew.Seconds(), maxAssertionLifetime.Seconds()
	times := map[string]float64{}
	for _, name := range []string{"exp", "iat"} {
		value, present := claims[name]
		if !present {
			continue
		}
		n, ok := value.(json.Number)
		f, err := n.Float64()
		if !ok || err != nil {
			return 0, refuse("assertion %s claim must be a number", name)
		}
		times[name] = f
	}
	exp, hasExp := times["exp"]
	iat, hasIat := times["iat"]
	// auth.JWTVerifier has already checked exp and nbf on the real clock.
	// exp is checked again on the proxy's clock, which also decides how
	// long the jti is kept, so the jti is never forgotten while the
	// assertion is still accepted.
	switch {
	case !hasExp:
		return 0, refuse("assertion must include exp claim")
	case exp <= now:
		return 0, refuse("assertion has expired")
	case hasIat && iat > now+skew:
		return 0, refuse("assertion iat is in the future")
	case hasIat && exp-iat > lifetime:
		return 0, refuse("assertion lifetime too long (max %.0fs)", lifetime)
	case !hasIat && exp > now+lifetime:
		return 0, refuse("assertion exp too far in future (max %.0fs)", lifetime)
	}
	return exp, nil
}

// verifier returns an issuer's verifier, discovering its JWKS the first
// time. After a failed discovery the issuer is refused for
// discoveryBackoff without another fetch.
func (v *assertionValidator) verifier(ctx context.Context, iss string, trusted *assertionIssuer) (*auth.JWTVerifier, error) {
	trusted.mu.Lock()
	defer trusted.mu.Unlock()
	if trusted.verifier != nil {
		return trusted.verifier, nil
	}
	if !trusted.failedAt.IsZero() && v.now().Sub(trusted.failedAt) < discoveryBackoff {
		return nil, refuse("OIDC discovery for issuer %q recently failed; backing off", iss)
	}
	jwksURI := v.config.JWKSURIs[iss]
	if jwksURI == "" {
		// The fetch outlives a request that ends, bounded by discovery's own
		// timeout: a client that hangs up mid-fetch would otherwise put a
		// trusted issuer in backoff for every client.
		config, err := FetchOIDCConfiguration(context.WithoutCancel(ctx), strings.TrimRight(iss, "/")+"/.well-known/openid-configuration", DiscoveryOptions{HTTPClient: v.config.HTTPClient, Now: v.now})
		if err != nil {
			trusted.failedAt = v.now()
			return nil, refuse("OIDC discovery for issuer %q failed: %v", iss, err)
		}
		jwksURI = config.JWKSURI
	}
	algorithm := v.config.Algorithm
	if a, ok := v.config.Algorithms[iss]; ok {
		algorithm = a
	}
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:    jwksURI,
		Issuer:     []string{iss},
		Audience:   v.audience,
		Algorithm:  algorithm,
		HTTPClient: v.config.HTTPClient,
		Logger:     v.logger,
	})
	if err != nil {
		trusted.failedAt = v.now()
		return nil, refuse("issuer %q: %v", iss, err)
	}
	trusted.verifier = verifier
	return verifier, nil
}

// decodeJWTParts decodes a compact JWT's header and payload without
// checking its signature, so the validator can read typ and iss before it
// fetches any keys. Both must be JSON objects.
func decodeJWTParts(token string) (header, payload map[string]any, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil, errors.New("not a compact JWT")
	}
	decoded := make([]map[string]any, 2)
	for i := range decoded {
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[i], "="))
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(raw, &decoded[i]); err != nil || decoded[i] == nil {
			return nil, nil, errors.New("header and payload must be JSON objects")
		}
	}
	return decoded[0], decoded[1], nil
}

// assertionScopes returns the scopes an assertion grants, from scope, or
// scp as a list or a string.
func assertionScopes(claims map[string]any) []string {
	if scope, ok := claims["scope"].(string); ok {
		return strings.Fields(scope)
	}
	switch scp := claims["scp"].(type) {
	case []any:
		scopes := make([]string, 0, len(scp))
		for _, s := range scp {
			scopes = append(scopes, fmt.Sprint(s))
		}
		return scopes
	case string:
		return strings.Fields(scp)
	}
	return nil
}
