// Command elicitation collects form answers during a tool call.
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
	nameForm struct {
		Name string `json:"name"`
	}
	surveyForm struct {
		FavoriteColor string `json:"favorite_color"`
		LuckyNumber   int    `json:"lucky_number"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("Elicitation Demo")
	fastmcp.AddTool(s, "greet", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[nameForm](ctx, "name", "What is your name?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() {
			return "Maybe next time!", nil
		}
		return "Hello, " + answer.Value.Name + "!", nil
	})
	fastmcp.AddTool(s, "survey", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[surveyForm](ctx, "survey", "Tell us about yourself")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() {
			return "Survey skipped.", nil
		}
		return fmt.Sprintf("Got it — you like %s and your lucky number is %d.", answer.Value.FavoriteColor, answer.Value.LuckyNumber), nil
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
