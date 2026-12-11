package events

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// secretPrefix starts every webhook signing secret, as Standard Webhooks
// names them.
const secretPrefix = "whsec_"

// subscriptionIDHeader carries the subscription a delivery belongs to.
const subscriptionIDHeader = "X-MCP-Subscription-Id"

// defaultTolerance is how old or how far ahead a delivery's timestamp may
// be, as Standard Webhooks recommends.
const defaultTolerance = 300 * time.Second

// ErrWebhookVerification is the error [VerifyWebhook] wraps when a
// delivery's headers are missing, its timestamp is outside the tolerance,
// or no signature matches.
var ErrWebhookVerification = errors.New("events: webhook verification failed")

// NewWebhookSecret returns a fresh signing secret for events/subscribe:
// "whsec_" and 32 random bytes in base64.
func NewWebhookSecret() string {
	var key [32]byte
	_, _ = rand.Read(key[:])
	return secretPrefix + base64.StdEncoding.EncodeToString(key[:])
}

// secretBytes returns the key a whsec_ secret encodes, or, when it is not
// one, what is wrong with it in Python FastMCP's words, which events/subscribe
// sends to the client.
func secretBytes(secret string) (key []byte, problem string) {
	encoded, ok := strings.CutPrefix(secret, secretPrefix)
	if !ok {
		return nil, "A webhook secret starts with whsec_"
	}
	// Python's b64decode(validate=True) refuses line breaks, which Go's
	// decoder skips.
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || strings.ContainsAny(encoded, "\r\n") {
		return nil, "A webhook secret is whsec_ followed by base64"
	}
	if len(key) < 24 || len(key) > 64 {
		return nil, "A webhook secret encodes 24 to 64 bytes"
	}
	return key, ""
}

// sign returns the v1 signature of one delivery. The secret was checked
// when the subscription was made.
func sign(key []byte, messageID string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(messageID + "." + strconv.FormatInt(timestamp, 10) + "."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// signedHeaders returns the headers one delivery carries, signed at now.
func signedHeaders(key []byte, messageID, subscriptionID string, body []byte, now time.Time) http.Header {
	timestamp := now.Unix()
	h := http.Header{
		"Content-Type":      {"application/json"},
		"Webhook-Id":        {messageID},
		"Webhook-Timestamp": {strconv.FormatInt(timestamp, 10)},
		"Webhook-Signature": {sign(key, messageID, timestamp, body)},
	}
	h.Set(subscriptionIDHeader, subscriptionID)
	return h
}

// A VerifyOption configures [VerifyWebhook].
type VerifyOption func(*verifyConfig)

type verifyConfig struct {
	tolerance time.Duration
}

// WithTolerance sets how far a delivery's timestamp may be from now
// before [VerifyWebhook] refuses it. The default is five minutes.
func WithTolerance(d time.Duration) VerifyOption {
	return func(c *verifyConfig) { c.tolerance = d }
}

// VerifyWebhook checks a webhook delivery's signature and age, then
// decodes its body, as Python FastMCP's verify_webhook does. Pass the raw
// body exactly as received. secrets holds the subscription's secret, or
// several while one is being rotated. A body with a "type" member is a
// control message ("gap", "terminated", or "verification"); any other
// body is one event.
//
// The error wraps [ErrWebhookVerification] when the Standard Webhooks
// headers are missing, the timestamp is outside the tolerance, or no
// signature matches; a body that is not a JSON object is a decoding
// error.
func VerifyWebhook(secrets []string, header http.Header, body []byte, opts ...VerifyOption) (map[string]any, error) {
	cfg := verifyConfig{tolerance: defaultTolerance}
	for _, o := range opts {
		o(&cfg)
	}
	messageID := header.Get("Webhook-Id")
	timestamp := header.Get("Webhook-Timestamp")
	signatures := header.Get("Webhook-Signature")
	if messageID == "" || timestamp == "" || signatures == "" {
		return nil, fmt.Errorf("%w: missing Standard Webhooks headers", ErrWebhookVerification)
	}
	sent, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid webhook-timestamp", ErrWebhookVerification)
	}
	// Compared without subtracting sent, which a timestamp near the ends
	// of int64 would wrap past the tolerance.
	now, tolerance := time.Now().Unix(), int64(cfg.tolerance/time.Second)
	if sent < now-tolerance || sent > now+tolerance {
		return nil, fmt.Errorf("%w: delivery timestamp is outside the tolerance", ErrWebhookVerification)
	}
	offered := strings.Fields(signatures)
	for _, secret := range secrets {
		key, problem := secretBytes(secret)
		if problem != "" {
			continue
		}
		expected := []byte(sign(key, messageID, sent, body))
		for _, given := range offered {
			if hmac.Equal(expected, []byte(given)) {
				var decoded map[string]any
				if err := json.Unmarshal(body, &decoded); err != nil {
					return nil, fmt.Errorf("events: decoding a webhook body: %w", err)
				}
				return decoded, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: no signature matches", ErrWebhookVerification)
}
