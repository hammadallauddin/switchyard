package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// KafkaTopic is a topic the service publishes to.
type KafkaTopic struct {
	Name       string
	Partitions int32 // how many; more lets more consumers share the load
	Replicas   int16 // copies of each partition; 1 for a single broker
}

// NewKafkaProducer connects a producer to brokers and checks one answers.
// Records wait for every in-sync replica (acks=all) and the producer is
// idempotent, so a retry never writes a record twice. Close it when done.
func NewKafkaProducer(ctx context.Context, brokers []string, clientID string) (*kgo.Client, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(clientID),
		kgo.RequiredAcks(kgo.AllISRAcks()),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}
	if err := client.Ping(ctx); err != nil {
		client.Close()
		return nil, fmt.Errorf("ping kafka: %w", err)
	}
	return client, nil
}

// NewKafkaConsumer connects a consumer of topic that starts at its end, with
// no consumer group: every replica reads every record from now on, which
// suits change signals that each replica must see. Close it when done.
func NewKafkaConsumer(ctx context.Context, brokers []string, clientID, topic string) (*kgo.Client, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(clientID),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka consumer: %w", err)
	}
	if err := client.Ping(ctx); err != nil {
		client.Close()
		return nil, fmt.Errorf("ping kafka: %w", err)
	}
	return client, nil
}

// KafkaGroup is a consumer group reading one topic.
type KafkaGroup struct {
	Name  string // the group; its committed offsets outlive the process
	Topic string
}

// NewKafkaGroupConsumer connects a member of group. The group's members
// share the topic's partitions; a new group starts at the topic's start.
// Offsets are committed only by the caller (CommitRecords), after it has
// handled the records. A rebalance can hand a partition to another member
// before the records in hand are committed, so they may be read twice: the
// caller must handle a record more than once safely. Close it when done:
// the member leaves the group.
func NewKafkaGroupConsumer(
	ctx context.Context, brokers []string, clientID string, group KafkaGroup,
) (*kgo.Client, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID(clientID),
		kgo.ConsumerGroup(group.Name),
		kgo.ConsumeTopics(group.Topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka group consumer: %w", err)
	}
	if err := client.Ping(ctx); err != nil {
		client.Close()
		return nil, fmt.Errorf("ping kafka: %w", err)
	}
	return client, nil
}

// EnsureKafkaTopic creates topic unless it exists. Topics are created by the
// service, not on first write, so their partitions and replicas are chosen.
func EnsureKafkaTopic(ctx context.Context, client *kgo.Client, topic KafkaTopic) error {
	response, err := kadm.NewClient(client).CreateTopic(ctx, topic.Partitions, topic.Replicas, nil, topic.Name)
	if err == nil {
		err = response.Err
	}
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create kafka topic %s: %w", topic.Name, err)
	}
	return nil
}
