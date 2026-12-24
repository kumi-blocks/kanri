package command

import (
	"context"
	"sync"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

// DefaultCheckpointEvery is the heartbeat of the tenant topic (ADR 09 section 4.2).
const DefaultCheckpointEvery = 30 * time.Second

type Relay interface {
	RelayPending(ctx context.Context) error
}

type PublishRegistryDeps struct {
	Relay           Relay
	Publication     domain.RegistryPublication
	Topic           domain.RegistryTopic
	Clock           clock.Clock
	CheckpointEvery time.Duration
}

// PublishRegistry runs on every tick of the worker: it relays the outbox and, every CheckpointEvery, publishes the
// heartbeat with the digest of what the topic has.
type PublishRegistry struct {
	deps PublishRegistryDeps
	mu   sync.Mutex
	last time.Time
}

func NewPublishRegistry(deps PublishRegistryDeps) *PublishRegistry {
	if deps.CheckpointEvery <= 0 {
		deps.CheckpointEvery = DefaultCheckpointEvery
	}
	return &PublishRegistry{deps: deps}
}

func (uc *PublishRegistry) Execute(ctx context.Context) error {
	if err := uc.deps.Relay.RelayPending(ctx); err != nil {
		return err
	}
	now := uc.deps.Clock.Now()
	uc.mu.Lock()
	due := now.Sub(uc.last) >= uc.deps.CheckpointEvery
	uc.mu.Unlock()
	if !due {
		return nil
	}
	published, err := uc.deps.Publication.RunLocked(ctx, func(ctx context.Context) error {
		return uc.publishCheckpoint(ctx, now)
	})
	if err == nil && published {
		uc.mu.Lock()
		uc.last = now
		uc.mu.Unlock()
	}
	return err
}

// publishCheckpoint skips while a tenant has a version to publish: a consumer takes the heartbeat as proof that it
// knows every change, and an extension switch relies on that to take effect (ADR 41 section 3).
func (uc *PublishRegistry) publishCheckpoint(ctx context.Context, now time.Time) error {
	pending, err := uc.deps.Publication.HasUnpublishedTenants(ctx)
	if err != nil || pending {
		return err
	}
	versions, err := uc.deps.Publication.ListPublishedVersions(ctx)
	if err != nil {
		return err
	}
	var digest uint64
	count := 0
	for _, v := range versions {
		if v.Removed {
			continue
		}
		digest ^= registry.HashVersion(v.TenantID, v.Version)
		count++
	}
	return uc.deps.Topic.PublishCheckpoint(ctx, registry.Checkpoint{PublishedAt: now, Tenants: count, Digest: registry.FormatDigest(digest)})
}
