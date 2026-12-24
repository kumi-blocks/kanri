package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/auditfact"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	// MinCompactionLag and DeleteRetention follow ADR 09 section 4.2: a slow consumer still sees a tombstone.
	MinCompactionLag = time.Hour
	DeleteRetention  = 7 * 24 * time.Hour
	readDeadline     = time.Minute
)

type Config struct {
	Brokers     []string
	Topic       string
	Source      string
	Replication int16
	// PlatformTenantID is the tenantid of the checkpoint, which belongs to no customer tenant.
	PlatformTenantID ids.UUID
	ClientOptions    []kgo.Opt
}

type Topic struct {
	cfg      Config
	producer *kgo.Client
	admin    *kadm.Client
}

var _ domain.RegistryTopic = (*Topic)(nil)

func NewTopic(cfg Config, producer *kgo.Client) *Topic {
	return &Topic{cfg: cfg, producer: producer, admin: kadm.NewClient(producer)}
}

// EnsureTopic creates kanri.tenant.v1 compacted with one partition, or confirms the one that exists is.
func (t *Topic) EnsureTopic(ctx context.Context) error {
	configs := map[string]*string{
		"cleanup.policy":        new("compact"),
		"min.compaction.lag.ms": new(strconv.FormatInt(MinCompactionLag.Milliseconds(), 10)),
		"delete.retention.ms":   new(strconv.FormatInt(DeleteRetention.Milliseconds(), 10)),
	}
	resp, err := t.admin.CreateTopic(ctx, 1, t.cfg.Replication, configs, t.cfg.Topic)
	if err == nil {
		err = resp.Err
	}
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("kafka: create %s: %w", t.cfg.Topic, err)
	}
	return registry.CheckTopic(ctx, t.admin, t.cfg.Topic)
}

// EnsureAuditTopic creates kanri.audit.v1, where the relay publishes the audit facts Kiroku reads (ADR 23), or
// leaves the one that exists.
func (t *Topic) EnsureAuditTopic(ctx context.Context) error {
	topic := auditfact.BuildTopicConfig(audit.Product)
	configs := map[string]*string{
		"cleanup.policy": new(topic.CleanupPolicy),
		"retention.ms":   new(strconv.FormatInt(topic.Retention.Milliseconds(), 10)),
	}
	resp, err := t.admin.CreateTopic(ctx, int32(topic.Partitions), t.cfg.Replication, configs, topic.Name) //nolint:gosec // a constant of kumi-events
	if err == nil {
		err = resp.Err
	}
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("kafka: create %s: %w", topic.Name, err)
	}
	return nil
}

func (t *Topic) PublishCheckpoint(ctx context.Context, c registry.Checkpoint) error {
	value, err := json.Marshal(c)
	if err != nil {
		return err
	}
	record := t.buildRecord([]byte(registry.CheckpointKey), value, registry.CheckpointType, t.cfg.PlatformTenantID, "registry")
	return t.producer.ProduceSync(ctx, record).FirstErr()
}

// PublishTombstone removes the tenant from the compacted topic: a null value under its key.
func (t *Topic) PublishTombstone(ctx context.Context, id ids.UUID) error {
	key := []byte(cloudevent.BuildPartitionKey(id, id.String()))
	record := t.buildRecord(key, nil, domain.EventRemoved, id, id.String())
	return t.producer.ProduceSync(ctx, record).FirstErr()
}

func (t *Topic) buildRecord(key, value []byte, eventType string, tenantID ids.UUID, subject string) *kgo.Record {
	headers := map[string]string{
		cloudevent.HeaderSpecVersion: cloudevent.SpecVersion,
		cloudevent.HeaderID:          ids.NewV7().String(),
		cloudevent.HeaderSource:      t.cfg.Source,
		cloudevent.HeaderType:        eventType,
		cloudevent.HeaderTime:        time.Now().UTC().Format(time.RFC3339Nano),
		cloudevent.HeaderSubject:     subject,
		cloudevent.HeaderTenantID:    tenantID.String(),
	}
	if value != nil {
		headers[cloudevent.HeaderContentType] = cloudevent.DefaultContentType
	}
	record := &kgo.Record{Topic: t.cfg.Topic, Key: key, Value: value}
	for k, v := range headers {
		record.Headers = append(record.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
	}
	return record
}

// ReadVersions reads the topic from its start to the end it has now: the last version of every tenant still there.
func (t *Topic) ReadVersions(ctx context.Context) (map[ids.UUID]int64, error) {
	ends, err := t.admin.ListEndOffsets(ctx, t.cfg.Topic)
	if err == nil {
		err = ends.Error()
	}
	if err != nil {
		return nil, fmt.Errorf("kafka: list end offset: %w", err)
	}
	end, _ := ends.Lookup(t.cfg.Topic, 0)
	versions := map[ids.UUID]int64{}
	if end.Offset <= 0 {
		return versions, nil
	}
	opts := append([]kgo.Opt{
		kgo.SeedBrokers(t.cfg.Brokers...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{t.cfg.Topic: {0: kgo.NewOffset().AtStart()}}),
	}, t.cfg.ClientOptions...)
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	readCtx, cancel := context.WithTimeout(ctx, readDeadline)
	defer cancel()
	for {
		fetches := client.PollFetches(readCtx)
		if err := readCtx.Err(); err != nil {
			return nil, fmt.Errorf("kafka: read %s: %w", t.cfg.Topic, err)
		}
		done := false
		fetches.EachRecord(func(record *kgo.Record) {
			applyVersion(versions, record)
			done = done || record.Offset+1 >= end.Offset
		})
		if done {
			return versions, nil
		}
	}
}

func applyVersion(versions map[ids.UUID]int64, record *kgo.Record) {
	if string(record.Key) == registry.CheckpointKey {
		return
	}
	id, err := registry.ParseKeyTenant(record.Key)
	if err != nil {
		return
	}
	if record.Value == nil {
		delete(versions, id)
		return
	}
	rec, err := registry.ParseRecord(record.Value)
	if err != nil || rec.TenantID != id {
		return
	}
	if rec.Version > versions[id] {
		versions[id] = rec.Version
	}
}
