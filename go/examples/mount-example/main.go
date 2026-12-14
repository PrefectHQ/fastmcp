// Command mount-example mounts weather and news under separate namespaces.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type forecastArgs struct {
	Location string `json:"location"`
}

func newServer() *fastmcp.Server {
	weather := fastmcp.New("Weather App")
	fastmcp.AddTool(weather, "get_weather_forecast", func(_ context.Context, in forecastArgs) (string, error) {
		return "Sunny skies for " + in.Location + " today!", nil
	})
	fastmcp.AddResource(weather, "weather://forecast", func(context.Context) (map[string]any, error) {
		return map[string]any{"temperature": 72, "conditions": "sunny", "humidity": 45, "wind_speed": 5}, nil
	})

	news := fastmcp.New("News App")
	fastmcp.AddTool(news, "get_news_headlines", func(context.Context, struct{}) ([]string, error) {
		return []string{"Tech company launches new product", "Local team wins championship", "Scientists make breakthrough discovery"}, nil
	})
	fastmcp.AddResource(news, "news://headlines", func(context.Context) (map[string]any, error) {
		return map[string]any{"top_story": "Breaking news: Important event happened", "categories": []string{"politics", "sports", "technology"}, "sources": []string{"AP", "Reuters", "Local Sources"}}, nil
	})

	s := fastmcp.New("Main App")
	fastmcp.AddTool(s, "check_app_status", func(context.Context, struct{}) (map[string]string, error) {
		return map[string]string{"status": "running", "version": "1.0.0", "uptime": "3h 24m"}, nil
	})
	s.Mount(weather, fastmcp.WithNamespace("weather"))
	s.Mount(news, fastmcp.WithNamespace("news"))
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
