//go:build integration

package kafka_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	kafkago "github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	tckafka "github.com/testcontainers/testcontainers-go/modules/kafka"

	kafkaconsumer "github.com/IQVO/pricing/internal/adapters/inbound/kafka"
	"github.com/IQVO/pricing/internal/adapters/outbound/memory"
	"github.com/IQVO/pricing/internal/application/usecases"
	"github.com/IQVO/pricing/internal/domain/itemprice"
)

// ADR 0012: a consumer group that joins while its topic does not exist yet
// must pick the topic up once it appears, without a restart. The
// offer-availability consumer (the only group consumer of this service)
// starts BEFORE its topic exists; the topic (and one valid CatalogItemCreated)
// appears afterwards; the consumer must apply it.
//
// The broker here has topic auto-creation DISABLED and the group coordinator
// is bootstrapped BEFORE any consumer starts. Both matter:
//
//   - A broker that auto-creates topics creates the topic from the consumer's
//     own metadata round trips, so the missing-topic window never exists
//     (the shared kafkatest broker auto-creates, so it is NOT used here).
//   - On a fresh cluster the FIRST group join fails for several seconds with
//     Group Coordinator Not Available (the internal offsets topic is still
//     bootstrapping); a topic appearing inside that window beats the first
//     successful join and masks the defect. A throwaway group bootstraps the
//     coordinator first, so the consumer's join succeeds immediately while its
//     topic is still missing: kafka-go's leader then assigns no partitions
//     and, with WatchPartitionChanges off (this repo's readers), nothing ever
//     triggers the rebalance when the topic appears.

var (
	noAutoCreateOnce    sync.Once
	noAutoCreateBrokers []string
	errNoAutoCreate     error
)

// startKafkaNoAutoCreate starts this file's dedicated Kafka container with
// auto.create.topics.enable=false and bootstraps its group coordinator.
func startKafkaNoAutoCreate(t *testing.T) []string {
	t.Helper()
	noAutoCreateOnce.Do(func() {
		ctx := context.Background()
		container, err := tckafka.Run(ctx, "confluentinc/confluent-local:7.6.1",
			tckafka.WithClusterID("pricing-topic-wait-itest"),
			testcontainers.WithEnv(map[string]string{"KAFKA_AUTO_CREATE_TOPICS_ENABLE": "false"}),
		)
		if err != nil {
			errNoAutoCreate = err
			return
		}
		// Torn down with the test binary's container reaper (ryuk).
		noAutoCreateBrokers, errNoAutoCreate = container.Brokers(ctx)
		if errNoAutoCreate == nil {
			errNoAutoCreate = bootstrapGroupCoordinator(noAutoCreateBrokers)
		}
	})
	if errNoAutoCreate != nil {
		t.Fatalf("start no-auto-create kafka container: %v", errNoAutoCreate)
	}
	return noAutoCreateBrokers
}

// bootstrapGroupCoordinator joins a throwaway group on a throwaway topic and
// commits one offset, so the cluster's group coordinator (the internal
// offsets topic) is fully up before a consumer under test starts.
func bootstrapGroupCoordinator(brokers []string) error {
	topic := fmt.Sprintf("bootstrap.itest-%d", time.Now().UnixNano())
	if err := createTopic(brokers, topic); err != nil {
		return err
	}
	if err := publish(brokers, topic, []byte("boot"), []byte("bootstrap")); err != nil {
		return err
	}
	r := kafkago.NewReader(kafkago.ReaderConfig{Brokers: brokers, Topic: topic, GroupID: "bootstrap-" + topic})
	defer func() { _ = r.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, err := r.FetchMessage(ctx)
	if err != nil {
		return fmt.Errorf("bootstrap reader: %w", err)
	}
	return r.CommitMessages(ctx, m)
}

// createTopic creates a one-partition topic and waits for its leader.
func createTopic(brokers []string, topic string) error {
	conn, err := kafkago.Dial("tcp", brokers[0])
	if err != nil {
		return fmt.Errorf("dial broker: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.CreateTopics(kafkago.TopicConfig{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}); err != nil {
		return fmt.Errorf("create topic %s: %w", topic, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if parts, err := conn.ReadPartitions(topic); err == nil && len(parts) == 1 && parts[0].Leader.ID != 0 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("topic %s never got a leader", topic)
}

// publish writes one message, retrying while the just-created topic is still
// unknown to the broker that serves the produce request.
func publish(brokers []string, topic string, key, value []byte) error {
	w := &kafkago.Writer{Addr: kafkago.TCP(brokers...), Topic: topic, RequiredAcks: kafkago.RequireAll,
		BatchTimeout: 10 * time.Millisecond, Transport: &kafkago.Transport{}}
	defer func() { _ = w.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var err error
	for attempt := 0; attempt < 50; attempt++ {
		if err = w.WriteMessages(ctx, kafkago.Message{Key: key, Value: value}); err == nil || !errors.Is(err, kafkago.UnknownTopicOrPartition) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

func mustCreateAndPublish(t *testing.T, brokers []string, topic string, value []byte) {
	t.Helper()
	if err := createTopic(brokers, topic); err != nil {
		t.Fatal(err)
	}
	if err := publish(brokers, topic, []byte("k"), value); err != nil {
		t.Fatalf("publish to %s: %v", topic, err)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out after 60s waiting for: %s", what)
}

// TestOfferAvailabilityConsumerPicksUpTopicCreatedAfterStart is the red-first
// evidence for the topic-existence wait: the consumer started against a
// missing topic and stayed silent after the topic appeared.
func TestOfferAvailabilityConsumerPicksUpTopicCreatedAfterStart(t *testing.T) {
	brokers := startKafkaNoAutoCreate(t)
	clock := memory.NewClock(t0)
	store := memory.NewStore(clock)
	deps := usecases.Deps{
		ItemPrices: store.ItemPrices(), Catalog: store.Catalog(), Inbox: store.Inbox(), Outbox: store.Outbox(),
		UoW: store.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{}, Currency: "BRL",
	}
	// The consumer reads the real topic name: it is a constant of the adapter,
	// and this broker is private to the test, so no other test can see it.
	topic := kafkaconsumer.OfferAvailabilityTopic
	group := fmt.Sprintf("pricing-offer-availability-late-itest-%d", time.Now().UnixNano())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	c := kafkaconsumer.NewOfferAvailabilityConsumer(brokers, group, usecases.Consumer{Deps: deps}, logger)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer close(done); _ = c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done; _ = c.Close() })

	// Leave the consumer alone against the missing topic for a while: the
	// group join succeeds (the coordinator is up) and assigns nothing.
	time.Sleep(3 * time.Second)

	mustCreateAndPublish(t, brokers, topic, created(t, "evt-late-1", "sku-late"))
	eventually(t, "the consumer picked the topic up after it appeared", func() bool {
		got, err := store.Catalog().State(context.Background(), "sku-late")
		return err == nil && got == itemprice.CatalogActive
	})
}
