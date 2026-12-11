package fastmcp_test

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type DeployArgs struct {
	Service string `json:"service" jsonschema:"The service to deploy"`
}

type DeployApproval struct {
	Approve bool   `json:"approve" jsonschema:"Deploy now"`
	Reason  string `json:"reason,omitempty" jsonschema:"Why, for the audit log"`
}

func deploy(ctx context.Context, in DeployArgs) (string, error) {
	answer, err := fastmcp.Elicit[DeployApproval](ctx, "approval", "Deploy "+in.Service+" to production?")
	if err != nil {
		return "", err
	}
	if !answer.Accepted() || !answer.Value.Approve {
		return "did not deploy " + in.Service, nil
	}
	return fmt.Sprintf("deployed %s (%s)", in.Service, answer.Value.Reason), nil
}

func ExampleElicit_client() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	approve := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{
			"approve": true,
			"reason":  "hotfix",
		}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy", DeployArgs{Service: "checkout"}))
	_ = c.Close()
	// Output:
	// asked: Deploy checkout to production?
	// deployed checkout (hotfix) <nil>
}

func ExampleElicited() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "rollback", func(ctx context.Context, in DeployArgs) (string, error) {
		answer, err := fastmcp.Elicit[DeployApproval](ctx, "approval", "Roll back "+in.Service+"?")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("action %q, approve %v", answer.Action, answer.Value.Approve), nil
	})

	ctx := context.Background()
	dismiss := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "cancel"}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(dismiss))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "rollback", DeployArgs{Service: "checkout"}))
	_ = c.Close()
	// Output: action "cancel", approve false <nil>
}

func ExampleElicited_Accepted() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	decline := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "decline"}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(decline))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy", DeployArgs{Service: "checkout"}))
	_ = c.Close()
	// Output: did not deploy checkout <nil>
}

func ExampleElicit_noHandler() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	_, err = c.CallTool(ctx, "deploy", DeployArgs{Service: "checkout"})
	fmt.Println(err)
	_ = c.Close()
	// Output: calling "tools/call": fastmcp: the request needs the client's elicitation capability, which the client did not declare
}
