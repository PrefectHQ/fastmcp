package fastmcp

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// stateKDFInfo separates the key derived for request state from any other
// key a deployment derives from the same secret.
const stateKDFInfo = "fastmcp-go/request-state/v1/aes-256-gcm"

// The spec treats the requestState a client echoes as attacker-controlled,
// so every requestState this server sends is encrypted and authenticated,
// and bound to the call it was minted for.
type stateSealer struct{ aead cipher.AEAD }

func newStateSealer(secret []byte) stateSealer {
	key := must.Value(hkdf.Key(sha256.New, secret, nil, stateKDFInfo, 32))
	block := must.Value(aes.NewCipher(key))
	return stateSealer{must.Value(cipher.NewGCMWithRandomNonce(block))}
}

// envelope is the plaintext of a sealed requestState. The first six
// fields are the claims checked on every retry; the rest carry what the
// handler needs in its next round.
type envelope struct {
	Expires  int64  `json:"exp"` // Unix milliseconds
	Method   string `json:"m"`
	Target   string `json:"t"`
	Args     string `json:"a"` // hex SHA-256 of the canonical arguments
	Audience string `json:"aud"`
	// Principal is the hex SHA-256 of the caller's principal, or empty
	// for a caller without a token, so state that one caller was sent
	// does not work for another, which the Python SDK checks too.
	Principal string `json:"p,omitempty"`

	Answers mcp.InputResponseMap       `json:"answers,omitempty"`
	Values  map[string]json.RawMessage `json:"values,omitempty"`
}

// seal returns the requestState for the next round of the call b.
// It stays valid for the server's WithStateTTL.
func (s *Server) seal(b binding, answers mcp.InputResponseMap, values map[string]json.RawMessage) string {
	return s.sealFor(b, answers, values, s.cfg.stateTTL)
}

// sealFor is seal with a requestState that stays valid for ttl.
func (s *Server) sealFor(b binding, answers mcp.InputResponseMap, values map[string]json.RawMessage, ttl time.Duration) string {
	env := envelope{
		Expires:   time.Now().Add(ttl).UnixMilli(),
		Method:    b.Method,
		Target:    b.Name,
		Args:      argsDigest(b.Args),
		Audience:  s.name,
		Principal: principalDigest(b.Principal),
		Answers:   answers,
		Values:    values,
	}
	// The AEAD from NewGCMWithRandomNonce draws its own nonce and requires
	// a nil one here.
	sealed := s.sealer.aead.Seal(nil, nil, must.Value(json.Marshal(env)), nil) //nolint:gosec // G407: the nonce is random; see above
	return base64.RawURLEncoding.EncodeToString(sealed)
}

// unseal opens a requestState and checks that it was sealed by this server
// for the call b and has not expired. Every failure returns the same error,
// so a client learns nothing about which check failed.
func (s *Server) unseal(token string, b binding) (envelope, error) {
	sealed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return envelope{}, errBadState()
	}
	plain, err := s.sealer.aead.Open(nil, nil, sealed, nil)
	if err != nil {
		return envelope{}, errBadState()
	}
	var env envelope
	if err := json.Unmarshal(plain, &env); err != nil {
		return envelope{}, errBadState()
	}
	valid := time.Now().UnixMilli() <= env.Expires &&
		env.Method == b.Method &&
		env.Target == b.Name &&
		env.Args == argsDigest(b.Args) &&
		env.Audience == s.name &&
		subtle.ConstantTimeCompare([]byte(env.Principal), []byte(principalDigest(b.Principal))) == 1
	if !valid {
		return envelope{}, errBadState()
	}
	return env, nil
}

// errBadState matches the Python SDK's answer to a requestState it cannot
// accept.
func errBadState() error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Invalid or expired requestState"}
}

// argsDigest hashes the arguments as canonical JSON: decoded and encoded
// again, which sorts object keys, so a client that reorders keys between
// rounds still matches. Numbers stay exact because they decode as
// json.Number.
func argsDigest(args any) string {
	dec := json.NewDecoder(bytes.NewReader(must.Value(json.Marshal(args))))
	dec.UseNumber()
	var v any
	must.OK(dec.Decode(&v))
	sum := sha256.Sum256(must.Value(json.Marshal(v)))
	return hex.EncodeToString(sum[:])
}

// boundToCaller returns b bound to the principal of the request in ctx.
func boundToCaller(ctx context.Context, b binding) binding {
	b.Principal, _ = principalOf(ctx)
	return b
}

// principalOf returns the principal of the request in ctx, the
// (client_id, issuer, subject) triple of its token as compact JSON, as
// the Python SDK's principal_components and FastMCP's current_principal
// write it, with null for an issuer or subject the token does not have.
// It reports false for a request without a token. Two users of one OAuth
// client are distinct principals when the token has a subject.
func principalOf(ctx context.Context) (string, bool) {
	token, ok := AccessToken(ctx)
	if !ok {
		return "", false
	}
	nullable := func(s string, present bool) string {
		if !present {
			return "null"
		}
		return pythonJSONString(s)
	}
	iss, hasIss := token.Claims["iss"]
	issuer := ""
	if s, isString := iss.(string); isString {
		issuer = s
	} else if hasIss && iss != nil {
		issuer = fmt.Sprint(iss)
	}
	return "[" + pythonJSONString(token.ClientID) + "," +
		nullable(issuer, hasIss && iss != nil) + "," +
		nullable(token.Subject, token.Subject != "") + "]", true
}

// principalDigest returns the hex SHA-256 of principal, or "" for none.
func principalDigest(principal string) string {
	if principal == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(principal))
	return hex.EncodeToString(sum[:])
}
