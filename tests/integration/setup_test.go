//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/kumi-blocks/libs/kumi-testkit/go"
	"github.com/kumi-blocks/libs/kumi-testkit/go/kafkatest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"
)

var (
	postgresServer *pgtest.Server
	broker         *kafkatest.Broker
)

func TestMain(m *testing.M) {
	os.Exit(testkit.Run(m, setUp))
}

func setUp(ctx context.Context, teardown *testkit.Teardown) error {
	brokerStarted := make(chan error, 1)
	go func() {
		var err error
		broker, err = kafkatest.Start(ctx)
		brokerStarted <- err
	}()
	var err error
	postgresServer, err = pgtest.Start(ctx)
	if postgresServer != nil {
		teardown.Add(postgresServer.Terminate)
	}
	brokerErr := <-brokerStarted
	if broker != nil {
		teardown.Add(broker.Terminate)
	}
	return errors.Join(err, brokerErr)
}
