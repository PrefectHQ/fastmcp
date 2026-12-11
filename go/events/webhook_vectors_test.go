package events

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// webhookVectors is testdata/webhook_vectors.json, which
// testdata/webhook_vectors.py writes from Python FastMCP's own code.
type webhookVectors struct {
	Signatures []struct {
		Secret    string `json:"secret"`
		ID        string `json:"id"`
		Timestamp int64  `json:"timestamp"`
		Body      string `json:"body"`
		Signature string `json:"signature"`
	} `json:"signatures"`
	IDs []struct {
		ClientID     string  `json:"client_id"`
		Issuer       *string `json:"issuer"`
		Subject      *string `json:"subject"`
		URL          string  `json:"url"`
		Name         string  `json:"name"`
		Arguments    string  `json:"arguments"`
		Principal    string  `json:"principal"`
		Subscription string  `json:"subscription"`
		ClientIndex  string  `json:"client_index"`
		Verified     string  `json:"verified"`
	} `json:"ids"`
	Messages []struct {
		Subscription string  `json:"subscription"`
		Previous     string  `json:"previous"`
		Timestamp    *string `json:"timestamp"`
		Data         string  `json:"data"`
		Identity     string  `json:"identity"`
		Message      string  `json:"message"`
	} `json:"messages"`
	Controls []struct {
		Kind         string  `json:"kind"`
		Subscription string  `json:"subscription"`
		At           *string `json:"at"`
		ID           string  `json:"id"`
	} `json:"controls"`
	Hosts []struct {
		Host string `json:"host"`
		Key  string `json:"key"`
	} `json:"hosts"`
}

func loadVectors(t *testing.T) webhookVectors {
	t.Helper()
	data, err := os.ReadFile("testdata/webhook_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v webhookVectors
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSignaturesMatchPython(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t).Signatures {
		key, problem := secretBytes(v.Secret)
		if problem != "" {
			t.Fatalf("%s: %s", v.Secret, problem)
		}
		if got := sign(key, v.ID, v.Timestamp, []byte(v.Body)); got != v.Signature {
			t.Errorf("sign(%q) = %s, want %s", v.ID, got, v.Signature)
		}
	}
}

func TestVerifyWebhookAcceptsPythonSignatures(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t).Signatures[:3] {
		header := http.Header{"Webhook-Id": {v.ID}, "Webhook-Timestamp": {strconv.FormatInt(v.Timestamp, 10)}, "Webhook-Signature": {"v1,bm90IGl0 " + v.Signature}}
		if _, err := VerifyWebhook([]string{NewWebhookSecret(), v.Secret}, header, []byte(v.Body), WithTolerance(math.MaxInt64)); err != nil {
			t.Errorf("%s: %v", v.ID, err)
		}
	}
}

func TestDigestsMatchPython(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t).IDs {
		token := &fastmcp.VerifiedToken{ClientID: v.ClientID, Subject: deref(v.Subject), Claims: map[string]any{}}
		if v.Issuer != nil {
			token.Claims["iss"] = *v.Issuer
		}
		who := principal(token)
		args, err := argumentsObject(json.RawMessage(v.Arguments))
		if err != nil {
			t.Fatal(err)
		}
		got := [...]string{who, subscriptionID(who, v.URL, v.Name, args), clientIndex(who), "verified-" + digest(who, v.URL)[:32]}
		want := [...]string{v.Principal, v.Subscription, v.ClientIndex, v.Verified}
		if got != want {
			t.Errorf("%s %s:\n got %q\nwant %q", v.Principal, v.Arguments, got, want)
		}
	}
}

func TestMessageIDsMatchPython(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t).Messages {
		event := Record{Data: json.RawMessage(v.Data)}
		if v.Timestamp != nil {
			event.Timestamp, _ = time.Parse(time.RFC3339Nano, *v.Timestamp)
		}
		identity := eventDigest(v.Previous, event)
		if got := [2]string{identity, "msg_" + digest(v.Subscription, identity)[:32]}; got != [2]string{v.Identity, v.Message} {
			t.Errorf("%s: got %q, want %q and %q", v.Data, got, v.Identity, v.Message)
		}
	}
}

func TestControlIDsMatchPython(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t).Controls {
		if got := controlID(v.Kind, v.Subscription, deref(v.At)); got != v.ID {
			t.Errorf("%s: got %s, want %s", v.Kind, got, v.ID)
		}
	}
}

func TestVerificationKeysMatchPython(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t).Hosts {
		if got := "verifying-" + digest(v.Host)[:32]; got != v.Key {
			t.Errorf("%s: got %s, want %s", v.Host, got, v.Key)
		}
	}
}

func TestPythonFloatIsRepr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   float64
		want string
	}{
		{1, "1.0"},
		{0.1, "0.1"},
		{math.Copysign(0, -1), "-0.0"},
		{1e16, "1e+16"},
		{1e15, "1000000000000000.0"},
		{1e-4, "0.0001"},
		{1e-5, "1e-05"},
		{2.5e-300, "2.5e-300"},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
	}
	for _, c := range cases {
		if got := pythonFloat(c.in); got != c.want {
			t.Errorf("pythonFloat(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestPythonNumberReadsOutOfRangeFloatsAsInfinity(t *testing.T) {
	t.Parallel()
	if got := pythonNumber("1e400"); got != "Infinity" {
		t.Fatalf("got %s", got)
	}
}

func TestPythonISOIsIsoformat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   time.Time
		want string
	}{
		{time.Date(2026, 12, 11, 6, 0, 0, 123456789, time.UTC), "2026-12-11T06:00:00.123456Z"},
		{time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC), "2026-12-11T06:00:00Z"},
		{time.Date(2026, 12, 11, 6, 0, 0, 500000000, time.FixedZone("", 2*3600)), "2026-12-11T06:00:00.500000+02:00"},
	}
	for _, c := range cases {
		if got := pythonISO(c.in); got != c.want {
			t.Errorf("pythonISO(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestPrincipalWritesANonStringIssuerAsText(t *testing.T) {
	t.Parallel()
	got := principal(&fastmcp.VerifiedToken{ClientID: "c", Claims: map[string]any{"iss": json.Number("7")}})
	if got != `["c","7",null]` {
		t.Fatalf("got %s", got)
	}
}
