package providers

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

const (
	// azureOBOGrant is the grant type of an on-behalf-of request (RFC 7523).
	azureOBOGrant = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	// azureOBOTimeout bounds one exchange, as the proxy bounds its own
	// requests to Entra ID.
	azureOBOTimeout = 30 * time.Second
	// azureOBOMargin is how long before a kept token expires it is
	// exchanged again, as the Azure SDK refreshes it, so a tool never gets
	// a token that expires while it calls the API.
	azureOBOMargin = 5 * time.Minute
	// azureOBOMaxLifetime caps how long a token is kept, whatever
	// expires_in says, so a huge value cannot overflow the expiry.
	azureOBOMaxLifetime = 24 * time.Hour
	// azureOBOMaxEntries caps the tokens kept, as Python caps its
	// credentials at 128, dropping the least recently used.
	azureOBOMaxEntries = 128
)

// azureOBO exchanges user tokens for tokens to other APIs, and keeps the
// results.
type azureOBO struct {
	endpoint     string
	clientID     string
	clientSecret string
	client       *http.Client
	now          func() time.Time
	logger       *slog.Logger

	mu      sync.Mutex
	entries map[[sha256.Size]byte]azureOBOEntry
	order   [][sha256.Size]byte
}

type azureOBOEntry struct {
	token   string
	refresh time.Time
}

func newAzureOBO(proxy oauth.ProxyOptions) *azureOBO {
	now := proxy.Now
	if now == nil {
		now = time.Now
	}
	return &azureOBO{
		endpoint:     proxy.UpstreamTokenEndpoint,
		clientID:     proxy.UpstreamClientID,
		clientSecret: proxy.UpstreamClientSecret,
		client:       apiClient(proxy.HTTPClient, azureOBOTimeout),
		now:          now,
		logger:       cmp.Or(proxy.Logger, slog.Default()),
		entries:      map[[sha256.Size]byte]azureOBOEntry{},
	}
}

// azureOBOKey keys a kept token by the user's token and the scopes, in
// any order.
func azureOBOKey(assertion string, scopes []string) [sha256.Size]byte {
	sorted := slices.Sorted(slices.Values(scopes))
	return sha256.Sum256([]byte(assertion + "\x00" + strings.Join(sorted, " ")))
}

func (o *azureOBO) exchange(ctx context.Context, assertion string, scopes []string) (string, error) {
	switch {
	case o.clientSecret == "":
		return "", errors.New("providers: the on-behalf-of flow needs the app's UpstreamClientSecret")
	case assertion == "":
		return "", errors.New("providers: the on-behalf-of flow needs the user's token")
	case len(scopes) == 0:
		return "", errors.New("providers: the on-behalf-of flow needs at least one scope")
	}
	key := azureOBOKey(assertion, scopes)
	if token, ok := o.get(key); ok {
		return token, nil
	}
	token, lifetime, err := o.request(ctx, assertion, scopes)
	if err != nil {
		return "", err
	}
	o.put(key, token, lifetime)
	return token, nil
}

// request sends one on-behalf-of request and returns the token and its
// lifetime, which is zero when Entra ID did not give a usable one.
func (o *azureOBO) request(ctx context.Context, assertion string, scopes []string) (string, time.Duration, error) {
	form := url.Values{
		"grant_type":          {azureOBOGrant},
		"client_id":           {o.clientID},
		"client_secret":       {o.clientSecret},
		"assertion":           {assertion},
		"scope":               {strings.Join(scopes, " ")},
		"requested_token_use": {"on_behalf_of"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("providers: the on-behalf-of request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := send(o.client, req)
	if err != nil {
		return "", 0, fmt.Errorf("providers: the on-behalf-of request: %w", err)
	}
	var body struct {
		AccessToken      string `json:"access_token"`
		ExpiresIn        any    `json:"expires_in"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(resp.body, &body)
	if resp.status != http.StatusOK || body.AccessToken == "" {
		// Entra ID's description names the problem, such as missing
		// consent, and holds no secret; the logger gets it, and the error
		// names only the code.
		o.logger.Warn("Entra ID refused the on-behalf-of exchange", "status", resp.status, "error", body.Error, "description", body.ErrorDescription)
		code := body.Error
		if code == "" {
			code = "HTTP " + strconv.Itoa(resp.status)
		}
		return "", 0, fmt.Errorf("providers: Entra ID refused the on-behalf-of exchange: %s", code)
	}
	return body.AccessToken, azureLifetime(body.ExpiresIn), nil
}

// azureLifetime reads expires_in, a number or a string of one, capped at
// azureOBOMaxLifetime. A missing, negative, or unreadable one is zero.
func azureLifetime(value any) time.Duration {
	var seconds float64
	switch v := value.(type) {
	case float64:
		seconds = v
	case string:
		seconds, _ = strconv.ParseFloat(v, 64)
	}
	if !(seconds > 0) {
		return 0
	}
	return time.Duration(min(seconds, azureOBOMaxLifetime.Seconds()) * float64(time.Second))
}

func (o *azureOBO) get(key [sha256.Size]byte) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry, ok := o.entries[key]
	if !ok || !o.now().Before(entry.refresh) {
		return "", false
	}
	// The least recently used token is the one dropped when full.
	o.order = append(slices.DeleteFunc(o.order, func(k [sha256.Size]byte) bool { return k == key }), key)
	return entry.token, true
}

// put keeps a token until azureOBOMargin before it expires. One that
// expires sooner than that is not kept.
func (o *azureOBO) put(key [sha256.Size]byte, token string, lifetime time.Duration) {
	if lifetime <= azureOBOMargin {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.entries[key]; !ok {
		o.order = append(o.order, key)
	}
	o.entries[key] = azureOBOEntry{token: token, refresh: o.now().Add(lifetime - azureOBOMargin)}
	for len(o.order) > azureOBOMaxEntries {
		delete(o.entries, o.order[0])
		o.order = o.order[1:]
	}
}
