package command

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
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
	Audit           audit.Log
	Clock           clock.Clock
	Logger          *slog.Logger
	CheckpointEvery time.Duration
}

// PublishRegistry runs on every tick of the worker: it relays the outbox, removes the tenants whose 90 days passed
// and, every CheckpointEvery, publishes the heartbeat with the digest of what the topic has.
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
		if err := uc.removeDue(ctx, now); err != nil {
			return err
		}
		return uc.publishCheckpoint(ctx, now)
	})
	if err == nil && published {
		uc.mu.Lock()
		uc.last = now
		uc.mu.Unlock()
	}
	return err
}

// removeDue publishes the tombstone before it marks the tenant removed: a crash between the two sends it again.
func (uc *PublishRegistry) removeDue(ctx context.Context, now time.Time) error {
	due, err := uc.deps.Publication.ListDueRemovals(ctx, now)
	if err != nil {
		return err
	}
	for _, id := range due {
		if err = uc.deps.Topic.PublishTombstone(ctx, id); err != nil {
			return err
		}
		if err = uc.deps.Publication.MarkRemoved(ctx, id, now); err != nil {
			return err
		}
		if err = uc.deps.Audit.Record(ctx, audit.Entry{Actor: audit.System, TenantID: id, Action: "tenant.removed", TargetType: "tenant", TargetID: id.String(), At: now}); err != nil {
			return err
		}
		uc.deps.Logger.InfoContext(ctx, "tenant removed from the registry", "tenant_id", id.String())
	}
	return nil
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
