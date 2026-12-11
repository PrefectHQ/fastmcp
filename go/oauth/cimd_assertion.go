package oauth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/prefectlabs/fastmcp-go/auth"
)

// A ClientAssertionError refuses a private_key_jwt client assertion. Its
// message says what was wrong in the client's own terms and carries no
// text from a fetched document or key set, so it is safe to send to the
// client.
type ClientAssertionError struct{ Message string }

// Error returns the message, which the token endpoint sends after
// "Invalid client assertion: ".
func (e *ClientAssertionError) Error() string { return e.Message }

func refuseAssertion(format string, args ...any) error {
	return &ClientAssertionError{fmt.Sprintf(format, args...)}
}

// ValidatePrivateKeyJWT checks a client's RFC 7523 private_key_jwt
// assertion against its document's keys, inline jwks or fetched from
// jwks_uri through the ssrf package. The assertion must be signed with
// one of RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384, or ES512;
// name the client as iss and sub and tokenEndpoint as aud; have an exp no
// more than 300 seconds after its iat, or after now when it has no iat;
// and have a jti not seen before. Every refusal is a
// [*ClientAssertionError]. Python FastMCP's
// CIMDClientManager.validate_private_key_jwt.
func (m *CIMDManager) ValidatePrivateKeyJWT(ctx context.Context, assertion string, client *Client, tokenEndpoint string) error {
	if client == nil || client.CIMD == nil {
		return refuseAssertion("Client must have CIMD document for private_key_jwt")
	}
	doc := client.CIMD
	if doc.TokenEndpointAuthMethod != "private_key_jwt" {
		return refuseAssertion("CIMD document must specify private_key_jwt auth method")
	}
	header, err := decodeJWTHeader(assertion)
	if err != nil {
		return refuseAssertion("Invalid JWT assertion: %s", err)
	}
	alg, _ := header["alg"].(string)
	if !slices.Contains(cimdAssertionAlgorithms, alg) {
		return refuseAssertion("Unsupported assertion algorithm: %s", reprForError(header["alg"]))
	}
	verifier, err := m.verifier(doc, header, alg, client.ClientID, tokenEndpoint)
	if err != nil {
		return err
	}
	token, err := verifier.VerifyToken(ctx, assertion)
	if err != nil {
		// The verifier's error may quote a fetched key set, so the client
		// is told only that the assertion failed.
		return refuseAssertion("Invalid JWT assertion")
	}
	return m.checkClaims(ctx, token.Claims, client.ClientID)
}

// decodeJWTHeader decodes a compact JWT's header without checking anything else.
func decodeJWTHeader(token string) (map[string]any, error) {
	first, _, found := strings.Cut(token, ".")
	if !found {
		return nil, errors.New("not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(first, "="))
	if err != nil {
		return nil, errors.New("the header is not base64url")
	}
	var header map[string]any
	if json.Unmarshal(raw, &header) != nil || header == nil {
		return nil, errors.New("the header is not a JSON object")
	}
	return header, nil
}

// reprForError writes a header value roughly as Python's repr does, for an
// error message.
func reprForError(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + v + "'"
	}
	text, _ := json.Marshal(v)
	return string(text)
}

// verifier returns the verifier for an assertion: one per jwks_uri,
// client, token endpoint, and algorithm, kept so that the key set is not
// fetched for every assertion, or one built from the inline jwks.
func (m *CIMDManager) verifier(doc *CIMDDocument, header map[string]any, alg, clientID, tokenEndpoint string) (*auth.JWTVerifier, error) {
	opts := auth.JWTOptions{Issuer: []string{clientID}, Audience: []string{tokenEndpoint}, Algorithm: alg}
	if doc.JWKSURI != "" {
		key := strings.Join([]string{doc.JWKSURI, clientID, tokenEndpoint, alg}, "|")
		m.mu.Lock()
		defer m.mu.Unlock()
		if v, ok := m.verifiers[key]; ok {
			return v, nil
		}
		// The key set is fetched through the fetcher, with its limits.
		opts.JWKSURI = doc.JWKSURI
		opts.HTTPClient = &http.Client{Transport: cimdJWKSTransport{m.fetcher, doc.JWKSURI}}
		// With a JWKS URI and an RSA or EC algorithm, NewJWTVerifier
		// has nothing to refuse; building it fetches nothing, so the lock
		// is not held across a network call.
		v, _ := auth.NewJWTVerifier(opts)
		if len(m.verifierAge) >= cimdMaxVerifiers {
			delete(m.verifiers, m.verifierAge[0])
			m.verifierAge = m.verifierAge[1:]
		}
		m.verifiers[key] = v
		m.verifierAge = append(m.verifierAge, key)
		return v, nil
	}
	var jwks map[string]any
	if json.Unmarshal(doc.JWKS, &jwks) != nil || len(jwks) == 0 {
		return nil, refuseAssertion("CIMD document must have jwks_uri or jwks for private_key_jwt")
	}
	jwk, err := inlineJWK(jwks, header)
	if err != nil {
		return nil, err
	}
	pemKey, err := jwkPEM(jwk)
	if err != nil {
		return nil, refuseAssertion("Failed to convert JWK to PEM: %s", err)
	}
	opts.PublicKey = pemKey
	v, err := auth.NewJWTVerifier(opts)
	if err != nil {
		// The key's type does not suit the algorithm.
		return nil, refuseAssertion("Invalid JWT assertion")
	}
	return v, nil
}

// inlineJWK picks the key of an inline JWKS that the header's kid names,
// or the only key when none matches.
func inlineJWK(jwks, header map[string]any) (map[string]any, error) {
	keys, _ := jwks["keys"].([]any)
	if len(keys) == 0 {
		return nil, refuseAssertion("JWKS document contains no keys")
	}
	kid, _ := header["kid"].(string)
	for _, k := range keys {
		if key, ok := k.(map[string]any); ok && kid != "" && key["kid"] == kid {
			return key, nil
		}
	}
	if len(keys) == 1 {
		key, _ := keys[0].(map[string]any)
		return key, nil
	}
	return nil, refuseAssertion("No matching key found for kid=%s in JWKS", cmpOr(kid, "None"))
}

// jwkPEM returns the public key of an RSA or EC JWK in PEM, which is what
// a JWTVerifier with a static key reads.
func jwkPEM(jwk map[string]any) (string, error) {
	field := func(name string) ([]byte, error) {
		text, ok := jwk[name].(string)
		if !ok {
			return nil, fmt.Errorf("the key's %s is missing", name)
		}
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(text, "="))
		if err != nil {
			return nil, fmt.Errorf("the key's %s is not base64url", name)
		}
		return b, nil
	}
	var key any
	switch jwk["kty"] {
	case "RSA":
		n, err := field("n")
		if err != nil {
			return "", err
		}
		e, err := field("e")
		if err != nil {
			return "", err
		}
		exponent := new(big.Int).SetBytes(e)
		if len(n) == 0 || !exponent.IsInt64() || exponent.Int64() < 2 || exponent.Int64() > math.MaxInt32 {
			return "", errors.New("the RSA key is not valid")
		}
		key = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exponent.Int64())}
	case "EC":
		curves := map[any]elliptic.Curve{"P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521()}
		curve, ok := curves[jwk["crv"]]
		if !ok {
			return "", errors.New("the curve is not supported")
		}
		x, err := field("x")
		if err != nil {
			return "", err
		}
		y, err := field("y")
		if err != nil {
			return "", err
		}
		size := (curve.Params().BitSize + 7) / 8
		x, y = bytes.TrimLeft(x, "\x00"), bytes.TrimLeft(y, "\x00")
		if len(x) > size || len(y) > size {
			return "", errors.New("the EC key's coordinates are too long")
		}
		point := make([]byte, 1+2*size)
		point[0] = 4
		copy(point[1+size-len(x):], x)
		copy(point[1+2*size-len(y):], y)
		ec, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return "", errors.New("the EC point is not on the curve")
		}
		key = ec
	default:
		// Python's message quotes the key type, which is text from the
		// fetched document.
		return "", errors.New("the key type is not supported")
	}
	// Both key types marshal: the RSA modulus is set and the curve is
	// one x509 knows.
	der, _ := x509.MarshalPKIXPublicKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// checkClaims applies Python FastMCP's assertion rules to claims the
// verifier has checked, in Python's order, and remembers the jti.
func (m *CIMDManager) checkClaims(ctx context.Context, claims map[string]any, clientID string) error {
	now := float64(m.now().UnixNano()) / 1e9
	exp, _ := claimNumber(claims["exp"])
	if exp == 0 {
		return refuseAssertion("Assertion must include exp claim")
	}
	if exp < now-cimdClockSkew {
		return refuseAssertion("Assertion has expired")
	}
	if iatClaim := claims["iat"]; claimTruthy(iatClaim) {
		iat, ok := claimNumber(iatClaim)
		switch {
		case !ok:
			return refuseAssertion("Assertion iat must be a number")
		case iat > now+cimdClockSkew:
			return refuseAssertion("Assertion iat is in the future")
		case exp-iat > cimdMaxAssertionLifetime:
			return refuseAssertion("Assertion lifetime too long: %ss (max %ds)", strconv.FormatFloat(exp-iat, 'f', -1, 64), cimdMaxAssertionLifetime)
		}
	} else if exp > now+cimdMaxAssertionLifetime {
		return refuseAssertion("Assertion exp too far in future (max %ds)", cimdMaxAssertionLifetime)
	}
	if sub, _ := claims["sub"].(string); sub != clientID {
		return refuseAssertion("Assertion sub claim must be %s", clientID)
	}
	if !claimTruthy(claims["jti"]) {
		return refuseAssertion("Assertion must include jti claim")
	}
	jti, ok := claims["jti"].(string)
	if !ok {
		return refuseAssertion("Assertion jti claim must be a string")
	}
	return m.replay.remember(ctx, clientID, jti, exp+cimdClockSkew, now)
}

// claimNumber reads a numeric claim as Python compares it: a JSON number,
// or a boolean as 0 or 1.
func claimNumber(v any) (float64, bool) {
	switch v := v.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case bool:
		n := 0.0
		if v {
			n = 1
		}
		return n, true
	}
	return 0, false
}

// claimTruthy reports whether Python counts a JSON value as true.
func claimTruthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	n, _ := claimNumber(v)
	return n != 0
}
