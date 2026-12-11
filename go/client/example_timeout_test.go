package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleWithTimeout() {
	ctx := context.Background()
	// patientServer's "hang" tool never answers.
	c, err := client.Connect(ctx, patientServer().InMemory(), client.WithTimeout(50*time.Millisecond))
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallTool(ctx, "hang", nil)
	fmt.Println(err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: client: tools/call: no answer within 50ms: the server did not answer within the client's timeout
}

func ExampleErrTimeout() {
	ctx := context.Background()
	c, err := client.Connect(ctx, patientServer().InMemory(), client.WithTimeout(50*time.Millisecond))
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallTool(ctx, "hang", nil)
	fmt.Println(errors.Is(err, client.ErrTimeout))
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}
