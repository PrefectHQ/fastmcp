package events_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/events"
	"github.com/prefectlabs/fastmcp-go/store"
)

type deployFinished struct {
	Service string `json:"service"`
}

// subscribeWebhook sends events/subscribe for deploy.finished to the MCP
// server at endpoint, as the holder of token, and prints the result's
// resultType or the error.
func subscribeWebhook(endpoint, token, callback, secret string) {
	params := map[string]any{
		"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "example", "version": "0"},
		},
		"name":     "deploy.finished",
		"delivery": map[string]any{"mode": "webhook", "url": callback, "secret": secret},
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "events/subscribe", "params": params})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "events/subscribe")
	req.Header.Set("Mcp-Name", "deploy.finished")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if i := bytes.LastIndex(body, []byte("data: ")); i >= 0 {
		body = body[i+len("data: "):]
	}
	var answer struct {
		Result struct {
			ResultType string `json:"resultType"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &answer)
	if answer.Error != nil {
		fmt.Println("error:", answer.Error.Message)
		return
	}
	fmt.Println("subscribed:", answer.Result.ResultType)
}

func ExampleWithWebhooks() {
	ctx := context.Background()

	// The receiver checks each POST's signature, echoes the verification
	// challenge the server sends before the first delivery, and handles
	// each event.
	secret := events.NewWebhookSecret()
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		msg, err := events.VerifyWebhook([]string{secret}, r.Header, body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		switch msg["type"] {
		case "verification":
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": msg["challenge"]})
		case "gap", "terminated":
			fmt.Println("control message:", msg["type"])
		default:
			fmt.Println("received", msg["name"], msg["data"])
		}
	}))
	defer receiver.Close()

	// The server offers webhook delivery to authenticated clients. This
	// receiver listens on loopback with a test certificate, so the example
	// allows private addresses and trusts that certificate; a real
	// receiver is public, and neither option is needed.
	transport, _ := receiver.Client().Transport.(*http.Transport)
	x := events.New(events.WithWebhooks(events.NewWebhooks(
		events.WithPrivateAddresses(),
		events.WithWebhookTLS(transport.TLSClientConfig),
		events.WithoutSender(),
	)))
	deploys := events.Define[deployFinished](x, "deploy.finished")
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"ci-token": {ClientID: "ci-bot"}}}
	server := fastmcp.New("ci", fastmcp.WithExtension(x), fastmcp.WithAuth(verifier))
	endpoint := httptest.NewServer(server.Handler())
	defer endpoint.Close()

	// A client subscribes with its callback URL and secret.
	subscribeWebhook(endpoint.URL, "ci-token", receiver.URL+"/hooks", secret)

	// The sender usually runs with the server and wakes on every emit;
	// WithoutSender leaves it to DeliverWebhooks.
	_ = deploys.Emit(ctx, deployFinished{Service: "api"})
	if err := x.DeliverWebhooks(ctx); err != nil {
		fmt.Println(err)
	}
	// Output:
	// subscribed: complete
	// received deploy.finished map[service:api]
}

// deliveryModes prints how x's event type "deploy.finished" is offered,
// as events/list lists it.
func deliveryModes(x *events.Extension) {
	events.Define[deployFinished](x, "deploy.finished")
	s := fastmcp.New("ci", fastmcp.WithExtension(x))
	c, err := client.Connect(context.Background(), s.InMemory(), client.WithEventsExtension())
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	types, err := c.ListEvents(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(types[0].Delivery)
}

func ExampleWebhooks() {
	w := events.NewWebhooks()
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleNewWebhooks() {
	w := events.NewWebhooks(
		events.WithLeases(time.Minute, 30*time.Minute),
		events.WithMaxSubscriptionsPerClient(20),
	)
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWebhookOption() {
	opts := []events.WebhookOption{events.WithRetryWindow(time.Hour), events.WithSendInterval(time.Second)}
	deliveryModes(events.New(events.WithWebhooks(events.NewWebhooks(opts...))))
	// Output: [poll push webhook]
}

func ExampleWithWebhookStore() {
	// Replicas that share a store each answer refreshes and send.
	shared := store.NewMemory()
	deliveryModes(events.New(events.WithWebhooks(events.NewWebhooks(events.WithWebhookStore(shared)))))
	// Output: [poll push webhook]
}

func ExampleWithLeases() {
	// Clients refresh at least every ten minutes, and at most every 30
	// seconds.
	w := events.NewWebhooks(events.WithLeases(30*time.Second, 10*time.Minute))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithSendInterval() {
	w := events.NewWebhooks(events.WithSendInterval(time.Second))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithRetryWindow() {
	// A receiver that is down for longer than an hour misses the events
	// it could not take.
	w := events.NewWebhooks(events.WithRetryWindow(time.Hour))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithoutSender() {
	// A host without a long-lived process calls DeliverWebhooks on a
	// schedule instead.
	w := events.NewWebhooks(events.WithoutSender())
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithPrivateAddresses() {
	// Only for receivers inside the server's own network.
	w := events.NewWebhooks(events.WithPrivateAddresses())
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithWebhookTLS() {
	w := events.NewWebhooks(events.WithWebhookTLS(&tls.Config{MinVersion: tls.VersionTLS13}))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithWebhookTimeout() {
	w := events.NewWebhooks(events.WithWebhookTimeout(2 * time.Second))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithMaxSubscriptionsPerClient() {
	w := events.NewWebhooks(events.WithMaxSubscriptionsPerClient(10))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleWithMaxVerificationsPerHost() {
	w := events.NewWebhooks(events.WithMaxVerificationsPerHost(5))
	deliveryModes(events.New(events.WithWebhooks(w)))
	// Output: [poll push webhook]
}

func ExampleExtension_DeliverWebhooks() {
	x := events.New(events.WithWebhooks(events.NewWebhooks(events.WithoutSender())))
	events.Define[deployFinished](x, "deploy.finished")
	// With no subscriptions, a pass sends nothing.
	fmt.Println(x.DeliverWebhooks(context.Background()))
	fmt.Println(events.New().DeliverWebhooks(context.Background()))
	// Output:
	// <nil>
	// events: webhook delivery is not configured
}

func ExampleSubscriber() {
	x := events.New()
	feed := events.Define[deployFinished](x, "deploy.finished")
	feed.SetReader(func(ctx context.Context, _ events.Poll) (events.Batch[deployFinished], error) {
		// Serve only what the subscriber may see: during a webhook
		// delivery this is the identity from its latest subscribe.
		if token, ok := events.Subscriber(ctx); !ok || token.ClientID != "ci-bot" {
			return events.Batch[deployFinished]{}, errors.New("not allowed")
		}
		return events.Batch[deployFinished]{Cursor: "now"}, nil
	})
	_, ok := events.Subscriber(context.Background())
	fmt.Println(ok)
	// Output: false
}

// The Standard Webhooks specification's example delivery.
var (
	exampleSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" //nolint:gosec // G101: the specification's published test secret
	exampleHeader = http.Header{
		"Webhook-Id":        {"msg_p5jXN8AQM9LWM0D4loKWxJek"},
		"Webhook-Timestamp": {"1614265330"},
		"Webhook-Signature": {"v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="},
	}
	exampleBody = []byte(`{"test": 2432232314}`)
)

func ExampleVerifyWebhook() {
	// The example delivery is from 2021, so the default five minutes of
	// tolerance would refuse it.
	msg, err := events.VerifyWebhook([]string{exampleSecret}, exampleHeader, exampleBody, events.WithTolerance(100*365*24*time.Hour))
	fmt.Println(msg, err)
	// Output: map[test:2.432232314e+09] <nil>
}

func ExampleVerifyOption() {
	var opts []events.VerifyOption
	opts = append(opts, events.WithTolerance(100*365*24*time.Hour))
	_, err := events.VerifyWebhook([]string{events.NewWebhookSecret(), exampleSecret}, exampleHeader, exampleBody, opts...)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleWithTolerance() {
	_, err := events.VerifyWebhook([]string{exampleSecret}, exampleHeader, exampleBody, events.WithTolerance(time.Minute))
	fmt.Println(err)
	// Output: events: webhook verification failed: delivery timestamp is outside the tolerance
}

func ExampleErrWebhookVerification() {
	tampered := []byte(`{"test": 1}`)
	_, err := events.VerifyWebhook([]string{exampleSecret}, exampleHeader, tampered, events.WithTolerance(100*365*24*time.Hour))
	fmt.Println(errors.Is(err, events.ErrWebhookVerification))
	// Output: true
}

func ExampleNewWebhookSecret() {
	secret := events.NewWebhookSecret()
	fmt.Println(secret[:6], len(secret))
	// Output: whsec_ 50
}
