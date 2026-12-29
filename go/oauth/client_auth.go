package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// jwtBearerAssertionType is the client_assertion_type of RFC 7523 client
// authentication.
const jwtBearerAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" //nolint:gosec // G101: a URN, not a credential

// A clientAuthError refuses a client's authentication, with a description
// the client sees.
type clientAuthError struct{ message string }

func (e *clientAuthError) Error() string { return e.message }

func authFailed(message string) error { return &clientAuthError{message} }

// authenticateClient authenticates the client of a token or revocation
// request, as the MCP SDK's ClientAuthenticator does: with the secret in
// the Authorization header or the form, or none, as the client registered.
// When the provider has a CIMD manager it also accepts an RFC 7523
// private_key_jwt assertion, as Python FastMCP's
// PrivateKeyJWTClientAuthenticator does, and fills in client_id from the
// assertion's subject when the form has none.
func (p *Provider) authenticateClient(ctx context.Context, r *http.Request, f form) (*Client, error) {
	clientID := f["client_id"]
	assertionType, _ := f.get("client_assertion_type")
	assertion, _ := f.get("client_assertion")
	inferred := false
	if p.opts.CIMD != nil && clientID == "" && assertionType == jwtBearerAssertionType {
		if assertion == "" {
			return nil, authFailed("Missing client_assertion")
		}
		subject, err := assertionSubject(assertion)
		if err != nil {
			return nil, err
		}
		clientID, inferred = subject, true
	}
	if clientID == "" {
		return nil, authFailed("Missing client_id")
	}
	client, err := p.client(ctx, clientID)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, authFailed("Invalid client_id")
	}
	if p.opts.CIMD != nil && client.TokenEndpointAuthMethod == "private_key_jwt" {
		if assertionType != jwtBearerAssertionType {
			return nil, authFailed("Invalid client_assertion_type: expected " + jwtBearerAssertionType)
		}
		if assertion == "" {
			return nil, authFailed("Missing client_assertion")
		}
		if err := p.opts.CIMD.ValidatePrivateKeyJWT(ctx, assertion, client, p.EndpointURL("/token")); err != nil {
			var refusal *ClientAssertionError
			if !errors.As(err, &refusal) {
				return nil, err
			}
			return nil, authFailed("Invalid client assertion: " + refusal.Message)
		}
		// The token request checks client_id is in the form, even when the
		// assertion named the client.
		f["client_id"] = clientID
		return client, nil
	}
	if inferred {
		return nil, authFailed("Client does not use private_key_jwt")
	}
	return checkClientSecret(client, clientID, r.Header.Get("Authorization"), f, time.Now())
}

// assertionSubject reads the sub claim of a client assertion without
// verifying it, only to find the client whose keys then verify it.
func assertionSubject(assertion string) (string, error) {
	parts := strings.Split(assertion, ".")
	invalid := authFailed("Invalid client assertion")
	if len(parts) != 3 {
		return "", invalid
	}
	var header map[string]any
	var claims any
	headerJSON, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	payload, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	if err1 != nil || err2 != nil || json.Unmarshal(headerJSON, &header) != nil || header == nil || json.Unmarshal(payload, &claims) != nil {
		return "", invalid
	}
	object, _ := claims.(map[string]any)
	subject, _ := object["sub"].(string)
	if subject == "" {
		return "", authFailed("Missing client assertion subject")
	}
	return subject, nil
}

// checkClientSecret checks the secret a request presents with the
// client's registered method, in constant time.
func checkClientSecret(client *Client, clientID, authorization string, f form, now time.Time) (*Client, error) {
	var presented string
	switch method := client.TokenEndpointAuthMethod; method {
	case "client_secret_basic":
		encoded, ok := strings.CutPrefix(authorization, "Basic ")
		if !ok {
			return nil, authFailed("Missing or invalid Basic authentication in Authorization header")
		}
		user, secret, err := decodeBasic(encoded)
		if err != nil {
			return nil, err
		}
		if user != clientID {
			return nil, authFailed("Client ID mismatch in Basic auth")
		}
		presented = secret
	case "client_secret_post":
		presented = f["client_secret"]
	case "none":
	default:
		if method == "" {
			method = "None"
		}
		return nil, authFailed("Unsupported auth method: " + method)
	}
	if client.TokenEndpointAuthMethod != "none" && !client.hasSecret() {
		return nil, authFailed("Client is registered for secret-based authentication but has no stored secret")
	}
	if !client.hasSecret() {
		return client, nil
	}
	if presented == "" {
		return nil, authFailed("Client secret is required")
	}
	if !client.secretMatches(presented) {
		return nil, authFailed("Invalid client_secret")
	}
	if expires := client.ClientSecretExpiresAt; expires != nil && *expires != 0 && *expires < now.Unix() {
		return nil, authFailed("Client secret has expired")
	}
	return client, nil
}

// decodeBasic reads RFC 6749 section 2.3.1 Basic credentials: base64 of
// the URL-encoded client ID and secret joined by a colon. As Python's
// b64decode does, it skips bytes outside the base64 alphabet.
func decodeBasic(encoded string) (user, secret string, err error) {
	invalid := authFailed("Invalid Basic authentication header")
	kept := strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '+' || r == '/' || r == '=' {
			return r
		}
		return -1
	}, encoded)
	decoded, decodeErr := base64.StdEncoding.DecodeString(kept)
	if decodeErr != nil || !utf8.Valid(decoded) {
		return "", "", invalid
	}
	user, secret, found := strings.Cut(string(decoded), ":")
	if !found {
		return "", "", invalid
	}
	return pyUnquote(user), pyUnquote(secret), nil
}

// authFailure returns the message of a client authentication failure, or
// false for another error, which the caller answers with 500.
func authFailure(err error) (string, bool) {
	var failure *clientAuthError
	if errors.As(err, &failure) {
		return failure.message, true
	}
	return "", false
}
