package oauth

import (
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The token_use values of the tokens a [jwtIssuer] issues. An access token
// carries none, which reads as tokenUseAccess.
const (
	tokenUseAccess  = "access"
	tokenUseRefresh = "refresh"
)

// errTokenInvalid is the error for a token the issuer did not issue, or
// one that is expired or of the wrong use; the reason is not for the
// client.
var errTokenInvalid = errors.New("oauth: the token is not a valid token of this proxy")

// jwtIssuer issues and checks the HS256 tokens an [Proxy] gives its
// clients. They are reference tokens: a jti that names the grant's
// upstream tokens, which are checked on every request. It is Python
// FastMCP's JWTIssuer, with the same claims and key, so a Go proxy and a
// Python proxy verify each other's tokens.
type jwtIssuer struct {
	issuer, audience string
	key              []byte
	now              func() time.Time
}

// issue signs a token with the claims Python's JWTIssuer writes, and
// extra, which holds token_use and grant for a refresh token.
func (i *jwtIssuer) issue(clientID string, scopes []string, jti string, expiresIn int64, upstreamClaims map[string]any, extra jwt.MapClaims) (string, error) {
	now := i.now().Unix()
	claims := jwt.MapClaims{
		"iss":       i.issuer,
		"aud":       i.audience,
		"client_id": clientID,
		"scope":     strings.Join(scopes, " "),
		"exp":       now + expiresIn,
		"iat":       now,
		"jti":       jti,
	}
	for k, v := range extra {
		claims[k] = v
	}
	if len(upstreamClaims) > 0 {
		claims["upstream_claims"] = upstreamClaims
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.key)
}

// accessToken issues an access token.
func (i *jwtIssuer) accessToken(clientID string, scopes []string, jti string, expiresIn int64, upstreamClaims map[string]any) (string, error) {
	return i.issue(clientID, scopes, jti, expiresIn, upstreamClaims, nil)
}

// refreshToken issues a refresh token that names its grant, which stays
// the same across rotations, so revocation can end the grant without
// reading the store.
func (i *jwtIssuer) refreshToken(clientID string, scopes []string, jti string, expiresIn int64, upstreamClaims map[string]any, grantID string) (string, error) {
	return i.issue(clientID, scopes, jti, expiresIn, upstreamClaims, jwt.MapClaims{"token_use": tokenUseRefresh, "grant": grantID})
}

// verify returns the claims of a token this issuer signed for use, which
// has not expired and names this issuer and audience.
//
// Python's JWTIssuer accepts a token without exp; this one does not, so
// a token signed with the key by mistake cannot last forever.
func (i *jwtIssuer) verify(token, use string) (jwt.MapClaims, error) {
	claims := jwt.MapClaims{}
	_, err := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithoutClaimsValidation()).
		ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return i.key, nil })
	if err != nil {
		return nil, errTokenInvalid
	}
	tokenUse := tokenUseAccess
	if v, ok := claims["token_use"]; ok {
		tokenUse, _ = v.(string)
	}
	exp, hasExp := claims["exp"].(float64)
	iss, _ := claims["iss"].(string)
	aud, _ := claims["aud"].(string)
	jti, _ := claims["jti"].(string)
	switch {
	case tokenUse != use,
		!hasExp || exp < pyTime(i.now()),
		iss != i.issuer,
		aud != i.audience,
		jti == "":
		return nil, errTokenInvalid
	}
	return claims, nil
}
