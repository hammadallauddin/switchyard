//go:build integration

package platform

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/testutil"
)

func TestKafka_ProduceToAnEnsuredTopic(t *testing.T) {
	t.Parallel()
	kafka, err := testutil.StartKafka(t.Context(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = kafka.Stop(context.WithoutCancel(t.Context())) })

	producer, err := NewKafkaProducer(t.Context(), []string{kafka.Broker}, "switchyard-test")
	require.NoError(t, err)
	t.Cleanup(producer.Close)

	topic := KafkaTopic{Name: "switchyard.test.v1", Partitions: 3, Replicas: 1}
	require.NoError(t, EnsureKafkaTopic(t.Context(), producer, topic))
	require.NoError(t, EnsureKafkaTopic(t.Context(), producer, topic), "an existing topic is fine")

	record := &kgo.Record{Topic: topic.Name, Key: []byte("team-1"), Value: []byte(`{"n":1}`)}
	require.NoError(t, producer.ProduceSync(t.Context(), record).FirstErr())

	consumer, err := kgo.NewClient(kgo.SeedBrokers(kafka.Broker), kgo.ConsumeTopics(topic.Name),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	t.Cleanup(consumer.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	fetches := consumer.PollFetches(ctx)
	require.NoError(t, fetches.Err())
	records := fetches.Records()
	require.Len(t, records, 1)
	assert.Equal(t, []byte(`{"n":1}`), records[0].Value)
}

func TestNewKafkaProducer_UnreachableBroker(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := NewKafkaProducer(ctx, []string{"127.0.0.1:1"}, "switchyard-test")
	require.Error(t, err)
}
