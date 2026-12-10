package fastmcp_test

import (
	"context"
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

type SalesQuery struct {
	Region string `json:"region" jsonschema:"Sales region, such as emea"`
}

type SalesFigures struct {
	Region string    `json:"region"`
	Months []float64 `json:"months"`
}

func salesByMonth(_ context.Context, in SalesQuery) (SalesFigures, error) {
	return SalesFigures{Region: in.Region, Months: []float64{12.5, 14, 13.25}}, nil
}

const salesChartHTML = `<!doctype html>
<title>Sales</title>
<canvas id="chart"></canvas>`

func salesChart(context.Context) (string, error) {
	return salesChartHTML, nil
}

func ExampleUI() {
	s := fastmcp.New("sales")
	fastmcp.AddTool(s, "sales_by_month", salesByMonth,
		fastmcp.Description("Monthly sales for one region, shown as a chart."),
		fastmcp.UI("ui://sales/chart"))
	fastmcp.AddResource(s, "ui://sales/chart", salesChart, fastmcp.MIMEType(fastmcp.MIMETypeApp))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	tools, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(tools[0].Meta["ui"])
	_ = c.Close()
	// Output: map[resourceUri:ui://sales/chart]
}

func ExampleMIMETypeApp() {
	s := fastmcp.New("sales")
	fastmcp.AddResource(s, "ui://sales/chart", salesChart, fastmcp.MIMEType(fastmcp.MIMETypeApp))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	page, err := c.ReadResource(ctx, "ui://sales/chart")
	if err != nil {
		panic(err)
	}
	fmt.Println(page.Contents[0].MIMEType)
	fmt.Println(page.Contents[0].Text)
	_ = c.Close()
	// Output:
	// text/html;profile=mcp-app
	// <!doctype html>
	// <title>Sales</title>
	// <canvas id="chart"></canvas>
}
