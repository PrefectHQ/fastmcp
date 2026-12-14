// Command persistent-state stores state across requests under an explicit session ID.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type (
	setArgs struct {
		SessionID fastmcp.SessionID `json:"session_id"`
		Key       string            `json:"key"`
		Value     string            `json:"value"`
	}
	getArgs struct {
		SessionID fastmcp.SessionID `json:"session_id"`
		Key       string            `json:"key"`
	}
	sessionArgs struct {
		SessionID fastmcp.SessionID `json:"session_id"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("StateExample")
	s.AddProvider(fastmcp.SessionProvider())
	fastmcp.AddTool(s, "set_value", func(ctx context.Context, in setArgs) (string, error) {
		session, err := fastmcp.GetSession(ctx, in.SessionID)
		if err != nil {
			return "", err
		}
		if err := session.Set(ctx, in.Key, in.Value); err != nil {
			return "", err
		}
		return fmt.Sprintf("Stored '%s' = '%s'", in.Key, in.Value), nil
	})
	fastmcp.AddTool(s, "get_value", func(ctx context.Context, in getArgs) (string, error) {
		session, err := fastmcp.GetSession(ctx, in.SessionID)
		if err != nil {
			return "", err
		}
		value, ok, err := fastmcp.SessionValue[string](ctx, session, in.Key)
		if err != nil {
			return "", err
		}
		if !ok {
			return "Key '" + in.Key + "' not found", nil
		}
		return fmt.Sprintf("'%s' = '%s'", in.Key, value), nil
	})
	fastmcp.AddTool(s, "list_session_info", func(ctx context.Context, in sessionArgs) (map[string]string, error) {
		session, err := fastmcp.GetSession(ctx, in.SessionID)
		if err != nil {
			return nil, err
		}
		return map[string]string{"session_id": string(session.ID()), "transport": fastmcp.Transport(ctx)}, nil
	})
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
