package fastmcp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

type ImportArgs struct {
	Source string `json:"source" jsonschema:"Where to import contacts from"`
}

func importContacts(ctx context.Context, in ImportArgs) (string, error) {
	fastmcp.Logger(ctx).Info("importing contacts", "source", in.Source)
	return "imported 3 contacts", nil
}

func ExampleLogger_client() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "import_contacts", importContacts)

	ctx := context.Background()
	rec := fastmcptest.NewRecorder()
	c, err := client.Connect(ctx, s.InMemory(), rec.Options()...)
	if err != nil {
		panic(err)
	}

	if _, err := c.CallTool(ctx, "import_contacts", ImportArgs{Source: "crm"}); err != nil {
		panic(err)
	}
	if err := rec.Wait(ctx, 1); err != nil {
		panic(err)
	}
	entry := rec.Logs()[0]
	data, _ := entry.Data.(map[string]any)
	extra, _ := data["extra"].(map[string]any)
	fmt.Println(entry.Level, data["msg"], extra["source"])
	_ = c.Close()
	// Output: info importing contacts crm
}

func syncContacts(ctx context.Context, _ struct{}) (string, error) {
	pages := []string{"A-H", "I-P", "Q-Z"}
	for i, page := range pages {
		fastmcp.Progress(ctx, float64(i+1), float64(len(pages)), "synced "+page)
	}
	return "synced", nil
}

func ExampleProgress() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "sync_contacts", syncContacts)

	ctx := context.Background()
	rec := fastmcptest.NewRecorder()
	c, err := client.Connect(ctx, s.InMemory(), rec.Options()...)
	if err != nil {
		panic(err)
	}

	if _, err := c.CallTool(ctx, "sync_contacts", nil); err != nil {
		panic(err)
	}
	if err := rec.Wait(ctx, 3); err != nil {
		panic(err)
	}
	for _, p := range rec.Progress() {
		fmt.Printf("%v/%v %s\n", p.Progress, p.Total, p.Message)
	}
	_ = c.Close()
	// Output:
	// 1/3 synced A-H
	// 2/3 synced I-P
	// 3/3 synced Q-Z
}

func ExampleRequestID() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		return "request " + fastmcp.RequestID(ctx), nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	fmt.Println(got, err)
	fmt.Printf("%q\n", fastmcp.RequestID(context.Background()))
	_ = c.Close()
	// Output:
	// request 2 <nil>
	// ""
}

// tenantHeader adds the X-Tenant header to every request a client sends.
type tenantHeader struct{ tenant string }

func (h tenantHeader) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Tenant", h.tenant)
	return http.DefaultTransport.RoundTrip(req)
}

func ExampleHeaders() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "tenant", func(ctx context.Context, _ struct{}) (string, error) {
		return "tenant " + fastmcp.Headers(ctx).Get("X-Tenant"), nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: tenantHeader{tenant: "acme"}}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "tenant", nil))
	_ = c.Close()
	// Output: tenant acme <nil>
}

// bearerToken adds an Authorization header to every request a client sends.
type bearerToken struct{ token string }

func (h bearerToken) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+h.token)
	return http.DefaultTransport.RoundTrip(req)
}

func ExampleAllHeaders() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "credential", func(ctx context.Context, _ struct{}) (string, error) {
		return fmt.Sprintf("Headers: %q, AllHeaders: %q",
			fastmcp.Headers(ctx).Get("Authorization"), fastmcp.AllHeaders(ctx).Get("Authorization")), nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearerToken{token: "s3cret"}}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "credential", nil))
	_ = c.Close()
	// Output: Headers: "", AllHeaders: "Bearer s3cret" <nil>
}

type MergeApproval struct {
	Merge bool `json:"merge" jsonschema:"Merge the duplicate contacts"`
}

func ExampleSetState() {
	scans := 0
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "merge_duplicates", func(ctx context.Context, _ struct{}) (string, error) {
		found, ok := fastmcp.State[int](ctx, "duplicates")
		if !ok {
			scans++
			found = 4
			if err := fastmcp.SetState(ctx, "duplicates", found); err != nil {
				return "", err
			}
		}
		answer, err := fastmcp.Elicit[MergeApproval](ctx, "merge", fmt.Sprintf("Merge %d duplicates?", found))
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value.Merge {
			return "merged nothing", nil
		}
		return fmt.Sprintf("merged %d duplicates after %d scan", found, scans), nil
	})

	ctx := context.Background()
	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"merge": true}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "merge_duplicates", nil))
	_ = c.Close()
	// Output: merged 4 duplicates after 1 scan <nil>
}

type ContactName struct {
	Name string `json:"name"`
}

func ExampleState_rounds() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "add_contact", func(ctx context.Context, _ struct{}) (string, error) {
		rounds, _ := fastmcp.State[int](ctx, "rounds")
		if err := fastmcp.SetState(ctx, "rounds", rounds+1); err != nil {
			return "", err
		}
		first, err := fastmcp.Elicit[ContactName](ctx, "first", "First name?")
		if err != nil {
			return "", err
		}
		last, err := fastmcp.Elicit[ContactName](ctx, "last", "Last name?")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("added %s %s in round %d", first.Value.Name, last.Value.Name, rounds+1), nil
	})

	ctx := context.Background()
	answer := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		names := map[string]string{"First name?": "Ada", "Last name?": "Lovelace"}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": names[message]}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(answer))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "add_contact", nil))
	_ = c.Close()
	// Output: added Ada Lovelace in round 3 <nil>
}

type Subscription struct {
	Address string `json:"address"`
}

func ExampleNeedInput() {
	s := fastmcp.New("newsletter")
	fastmcp.AddTool(s, "subscribe", func(ctx context.Context, _ struct{}) (string, error) {
		if asked, _ := fastmcp.State[bool](ctx, "asked"); !asked {
			if err := fastmcp.SetState(ctx, "asked", true); err != nil {
				return "", err
			}
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"email": &mcp.ElicitParams{
				Mode:    "form",
				Message: "Where should the newsletter go?",
				RequestedSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{"address": map[string]any{"type": "string", "format": "email"}},
					"required":   []string{"address"},
				},
			}})
		}
		answer, err := fastmcp.Elicit[Subscription](ctx, "email", "")
		if err != nil {
			return "", err
		}
		return "subscribed " + answer.Value.Address, nil
	})

	ctx := context.Background()
	answer := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"address": "ada@example.com"}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(answer))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "subscribe", nil))
	_ = c.Close()
	// Output:
	// asked: Where should the newsletter go?
	// subscribed ada@example.com <nil>
}

func ExampleClientCapabilities() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", func(ctx context.Context, _ struct{}) (string, error) {
		// Ask for approval only from a client that can answer; deploy to
		// staging otherwise.
		if fastmcp.ClientCapabilities(ctx).Elicitation == nil {
			return "deployed to staging", nil
		}
		approval, err := fastmcp.Elicit[DeployApproval](ctx, "approval", "Deploy to production?")
		if err != nil {
			return "", err
		}
		if !approval.Value.Approve {
			return "deployed to staging", nil
		}
		return "deployed to production", nil
	})

	ctx := context.Background()
	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}
	for _, opts := range [][]client.Option{nil, {client.WithElicitationHandler(approve)}} {
		c, err := client.Connect(ctx, s.InMemory(), opts...)
		if err != nil {
			panic(err)
		}
		fmt.Println(client.CallToolAs[string](ctx, c, "deploy", nil))
		_ = c.Close()
	}
	// Output:
	// deployed to staging <nil>
	// deployed to production <nil>
}
