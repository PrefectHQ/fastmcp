package events

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const testSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" //nolint:gosec // G101: the Standard Webhooks specification's test secret

// signedNow returns the headers of body signed with testSecret, sent at
// the given offset from now.
func signedNow(body string, offset time.Duration) http.Header {
	key, _ := secretBytes(testSecret)
	return signedHeaders(key, "msg_1", "sub_1", []byte(body), time.Now().Add(offset))
}

func TestVerifyWebhookRefusesWhatDoesNotCheckOut(t *testing.T) {
	t.Parallel()
	without := func(name string) func() http.Header {
		return func() http.Header {
			h := signedNow(`{}`, 0)
			h.Del(name)
			return h
		}
	}
	withValue := func(name, value string) func() http.Header {
		return func() http.Header {
			h := signedNow(`{}`, 0)
			h.Set(name, value)
			return h
		}
	}
	signedAt := func(offset time.Duration) func() http.Header {
		return func() http.Header { return signedNow(`{}`, offset) }
	}
	cases := []struct {
		name    string
		secrets []string
		header  func() http.Header
		want    string
	}{
		{"no id", []string{testSecret}, without("Webhook-Id"), "missing Standard Webhooks headers"},
		{"no timestamp", []string{testSecret}, without("Webhook-Timestamp"), "missing Standard Webhooks headers"},
		{"no signature", []string{testSecret}, without("Webhook-Signature"), "missing Standard Webhooks headers"},
		{"bad timestamp", []string{testSecret}, withValue("Webhook-Timestamp", "soon"), "invalid webhook-timestamp"},
		{"too old", []string{testSecret}, signedAt(-310 * time.Second), "outside the tolerance"},
		{"too new", []string{testSecret}, signedAt(310 * time.Second), "outside the tolerance"},
		{"2^63 seconds old", []string{testSecret}, func() http.Header {
			key, _ := secretBytes(testSecret)
			return signedHeaders(key, "msg_1", "sub_1", []byte(`{}`), time.Unix(time.Now().Unix()+math.MinInt64, 0))
		}, "outside the tolerance"},
		{"wrong secret", []string{NewWebhookSecret()}, signedAt(0), "no signature matches"},
		{"invalid secret", []string{"nope"}, signedAt(0), "no signature matches"},
		{"tampered", []string{testSecret}, withValue("Webhook-Id", "msg_2"), "no signature matches"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// The bubble's clock stands still, so a header signed 310
			// seconds out is still 310 seconds out when it is checked.
			var err error
			synctest.Test(t, func(*testing.T) {
				_, err = VerifyWebhook(c.secrets, c.header(), []byte(`{}`))
			})
			if !errors.Is(err, ErrWebhookVerification) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestVerifyWebhookAcceptsATimestampWithinTheTolerance(t *testing.T) {
	t.Parallel()
	body, err := VerifyWebhook([]string{testSecret}, signedNow(`{"type":"gap"}`, -time.Hour), []byte(`{"type":"gap"}`), WithTolerance(2*time.Hour))
	if err != nil || body["type"] != "gap" {
		t.Fatalf("body = %v, err = %v", body, err)
	}
}

func TestVerifyWebhookRefusesABodyThatIsNotAnObject(t *testing.T) {
	t.Parallel()
	_, err := VerifyWebhook([]string{testSecret}, signedNow(`[1]`, 0), []byte(`[1]`))
	if err == nil || errors.Is(err, ErrWebhookVerification) {
		t.Fatalf("err = %v, want a decoding error", err)
	}
}

func TestSecretBytesRefusesWhatIsNotAWebhookSecret(t *testing.T) {
	t.Parallel()
	cases := []struct{ secret, want string }{
		{"MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "A webhook secret starts with whsec_"},
		{"whsec_not base64!", "A webhook secret is whsec_ followed by base64"},
		{"whsec_MfKQ9r8GKYqrTwjU\nPD8ILPZIo2LaLaSw", "A webhook secret is whsec_ followed by base64"},
		{"whsec_c2hvcnQ=", "A webhook secret encodes 24 to 64 bytes"},
		{"whsec_" + strings.Repeat("A", 88), "A webhook secret encodes 24 to 64 bytes"},
	}
	for _, c := range cases {
		if _, problem := secretBytes(c.secret); problem != c.want {
			t.Errorf("secretBytes(%q) = %q, want %q", c.secret, problem, c.want)
		}
	}
}

func TestNewWebhookSecretIsAFreshValidSecret(t *testing.T) {
	t.Parallel()
	a, b := NewWebhookSecret(), NewWebhookSecret()
	key, problem := secretBytes(a)
	if problem != "" || len(key) != 32 || a == b {
		t.Fatalf("secrets %q and %q: %q", a, b, problem)
	}
}

func TestSignedHeadersCarryTheTimestampAndSubscription(t *testing.T) {
	t.Parallel()
	at := time.Unix(1765400000, 0)
	h := signedHeaders([]byte("k"), "msg_1", "sub_1", nil, at)
	if h.Get("Webhook-Timestamp") != strconv.FormatInt(at.Unix(), 10) || h.Get(subscriptionIDHeader) != "sub_1" || h.Get("Content-Type") != "application/json" {
		t.Fatalf("headers = %v", h)
	}
}
