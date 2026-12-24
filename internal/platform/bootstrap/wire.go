package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/accessaudit"
	"github.com/kumi-blocks/libs/kumi-auth/go/guard"
	"github.com/kumi-blocks/libs/kumi-auth/go/serviceclient"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/relay"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys/localkey"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys/vaulttransit"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-runtime/go/app"
	"github.com/kumi-blocks/libs/kumi-runtime/go/config"
	"github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kafka"
	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kagi"
	tenantspg "github.com/kumi-blocks/kanri/internal/tenants/adapters/postgres"
	tenantscmd "github.com/kumi-blocks/kanri/internal/tenants/command"
)

const (
	serviceName = "platform-kanri"
	eventSource = "/kanri"
	meterName   = "github.com/kumi-blocks/kanri"
)

func Run(ctx context.Context, version string) error {
	a, err := app.New(ctx, app.Options{ServiceName: serviceName, Version: version})
	if err != nil {
		return err
	}
	cfg, err := config.Load[Config]()
	if err != nil {
		return err
	}
	if err = cfg.checkInstallation(); err != nil {
		return err
	}
	platform, err := cfg.readPlatformTenant()
	if err != nil {
		return err
	}
	ring, err := openClientRing(ctx, cfg, a.Logger())
	if err != nil {
		return err
	}
	pool, err := postgres.NewPool(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer pool.Close()
	a.AddReadinessCheck("postgres", postgres.NewReadinessCheck(pool))
	verifier, err := buildLicenseVerifier()
	if err != nil {
		return err
	}
	modules := NewModules(pgtx.New(pool), cfg.Topic, platform, verifier, clock.System(), a.Logger())
	if err = modules.EnsurePlatformTenant(ctx, platform); err != nil {
		return err
	}
	if a.RunMode().RunsAPI() {
		if err = addAPI(a, cfg, modules, ring); err != nil {
			return err
		}
	}
	if a.RunMode().RunsWorker() {
		closeWorker, err := addWorker(ctx, a, cfg, modules, platform, ring)
		if err != nil {
			return err
		}
		defer closeWorker()
	}
	return a.Run(ctx)
}

func buildLicenseVerifier() (*license.Verifier, error) {
	trusted, err := license.LoadTrustedKeys()
	if err != nil {
		return nil, err
	}
	return license.NewVerifier(trusted)
}

func addAPI(a *app.App, cfg Config, m *Modules, ring *serviceclient.Ring) error {
	if err := cfg.checkAPI(); err != nil {
		return err
	}
	access, err := guard.New(guard.Config{Auth: cfg.Auth, Revocation: cfg.Revocation, Brokers: cfg.KafkaBrokers}, a.Logger())
	if err != nil {
		return err
	}
	a.AddAPI(access)
	a.AddReadinessCheck(access.Name(), access.Ready)
	recorder, err := addAccessAudit(a, cfg)
	if err != nil {
		return err
	}
	routerConfig := httpkit.RouterConfig{
		Installation: cfg.Auth.Installation, Verifier: access.Verifier(), Resolver: tenantspg.NewResolver(m.Tenants), Logger: a.Logger(),
		DocsMode: cfg.DocsMode, Catalog: ListCatalog(), Modules: BuildRoutes(m), AccessRecorder: recorder,
	}
	if ring != nil {
		routerConfig.ClientKeys = ring.NewJWKSHandler(a.Logger())
	}
	router, err := httpkit.NewRouter(routerConfig)
	if err != nil {
		return err
	}
	a.AddHTTPAPI("http-api", router)
	return nil
}

// addAccessAudit builds the recorder of the accesses to /kanri; with AUDIT_ACCESS_READS=kiroku the tenant read
// policy comes from Kiroku's settings topic, and the API is ready only once it has read them.
func addAccessAudit(a *app.App, cfg Config) (*accessaudit.Recorder, error) {
	source, watcher, err := accessaudit.NewSource(cfg.AccessAudit, cfg.KafkaBrokers, a.Logger())
	if err != nil {
		return nil, err
	}
	if watcher != nil {
		a.AddAPI(watcher)
		a.AddReadinessCheck("access-audit-settings", watcher.Ready)
	}
	return accessaudit.NewRecorder(accessaudit.RecorderConfig{Product: audit.Product, Source: source, Logger: a.Logger()})
}

// Worker is every loop of the worker mode, built once the topic is known to be right.
type Worker struct {
	Publish  *tenantscmd.PublishRegistry
	Audit    *tenantscmd.AuditRegistry
	Erasures *tenantscmd.ReportOverdueErasures
	Identity *tenantscmd.ReconcileIdentity
}

// NewWorker builds the worker over a producer; identity is nil when Kagi is not configured.
func NewWorker(m *Modules, topic *kafka.Topic, producer *kgo.Client, identity *kagi.Client, checkpointEvery time.Duration) (*Worker, error) {
	r, err := relay.New(m.Registry, producer, relay.Config{Source: eventSource, Logger: m.Logger})
	if err != nil {
		return nil, err
	}
	w := &Worker{
		Publish: tenantscmd.NewPublishRegistry(tenantscmd.PublishRegistryDeps{Relay: r, Publication: m.Registry, Topic: topic,
			Clock: m.Clock, CheckpointEvery: checkpointEvery}),
		Audit: tenantscmd.NewAuditRegistry(tenantscmd.AuditRegistryDeps{LifecycleDeps: m.Lifecycle, UnitOfWork: m.DB,
			Publication: m.Registry, Topic: topic, Logger: m.Logger}),
		Erasures: tenantscmd.NewReportOverdueErasures(tenantscmd.ReportOverdueErasuresDeps{Erasures: m.Tenants, Clock: m.Clock, Logger: m.Logger}),
	}
	if identity != nil {
		w.Identity = tenantscmd.NewReconcileIdentity(tenantscmd.ReconcileIdentityDeps{LifecycleDeps: m.Lifecycle, UnitOfWork: m.DB,
			Queue: m.Tenants, Identity: identity, Logger: m.Logger})
	}
	return w, nil
}

func addWorker(ctx context.Context, a *app.App, cfg Config, m *Modules, platform ids.UUID, ring *serviceclient.Ring) (func(), error) {
	if err := cfg.checkWorker(); err != nil {
		return nil, err
	}
	producer, err := relay.NewProducer(cfg.KafkaBrokers)
	if err != nil {
		return nil, err
	}
	topic := kafka.NewTopic(kafka.Config{Brokers: cfg.KafkaBrokers, Topic: cfg.Topic, Source: eventSource,
		Replication: cfg.TopicReplication, PlatformTenantID: platform}, producer)
	if err = errors.Join(topic.EnsureTopic(ctx), topic.EnsureAuditTopic(ctx)); err != nil {
		producer.Close()
		return nil, err
	}
	var identity *kagi.Client
	if ring != nil {
		if identity, err = kagi.NewClient(cfg.Kagi, cfg.Auth.Issuer, ring); err != nil {
			producer.Close()
			return nil, err
		}
	}
	w, err := NewWorker(m, topic, producer, identity, cfg.CheckpointEvery)
	if err != nil {
		producer.Close()
		return nil, err
	}
	logger := a.Logger()
	a.AddWorker(app.NewPollingLoop("registry-publish", cfg.RelayInterval, logger, w.Publish.Execute))
	auditRegistry := func(ctx context.Context) error {
		_, auditErr := w.Audit.Execute(ctx)
		return auditErr
	}
	if err = auditRegistry(ctx); err != nil {
		logger.WarnContext(ctx, "tenant topic not compared at start, the next pass tries again", "error", err)
	}
	a.AddWorker(app.NewPollingLoop("registry-audit", cfg.AuditEvery, logger, auditRegistry))
	a.AddWorker(app.NewPollingLoop("overdue-erasures", cfg.AuditEvery, logger, w.Erasures.Execute))
	if err = RegisterErasureMetrics(otel.Meter(meterName), m.Tenants, m.Clock); err != nil {
		producer.Close()
		return nil, err
	}
	if w.Identity != nil {
		a.AddWorker(app.NewPollingLoop("identity-reconcile", cfg.IdentityInterval, logger, func(ctx context.Context) error {
			_, identityErr := w.Identity.Execute(ctx)
			return identityErr
		}))
		if err = registerIdentityMetrics(m.Tenants, m.Clock); err != nil {
			producer.Close()
			return nil, err
		}
	}
	return producer.Close, nil
}

// openClientRing opens the keys the Kanri signs in to Kagi with, which the API publishes and the worker signs with. It is
// nil with a warning while KAGI_URL is empty: new tenants then stay in provisioning (ADR 13 section 5).
func openClientRing(ctx context.Context, cfg Config, logger *slog.Logger) (*serviceclient.Ring, error) {
	if cfg.Kagi.URL == "" {
		logger.WarnContext(ctx, "kagi is not configured, new tenants stay in provisioning", "env", "KAGI_URL")
		return nil, nil
	}
	keysConfig, err := keys.ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	opened, err := keys.Open(ctx, keysConfig, localkey.Factory{}, vaulttransit.Factory{})
	if err != nil {
		return nil, err
	}
	ring, err := serviceclient.NewRing(opened.Signer(), cfg.Kagi.ClientRing)
	if err != nil {
		return nil, err
	}
	return ring, ring.Ensure(ctx)
}

// RegisterErasureMetrics exports what an alert watches: above zero, a closed tenant is past its retention.
func RegisterErasureMetrics(meter metric.Meter, store *tenantspg.Store, c clock.Clock) error {
	overdue, err := meter.Int64ObservableGauge("kanri_erasure_overdue", metric.WithDescription("Closed tenants past their retention whose data was not erased"))
	if err != nil {
		return fmt.Errorf("register kanri_erasure_overdue: %w", err)
	}
	oldest, err := meter.Float64ObservableGauge("kanri_erasure_oldest_overdue_seconds", metric.WithUnit("s"),
		metric.WithDescription("Time since the retention of the most overdue closed tenant ended"))
	if err != nil {
		return fmt.Errorf("register kanri_erasure_oldest_overdue_seconds: %w", err)
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		now := c.Now()
		list, readErr := store.ListOverdueErasures(ctx, now)
		if readErr != nil {
			return readErr
		}
		var age time.Duration
		if len(list) > 0 {
			age = now.Sub(list[0].PurgeAfter)
		}
		o.ObserveInt64(overdue, int64(len(list)))
		o.ObserveFloat64(oldest, age.Seconds())
		return nil
	}, overdue, oldest)
	return err
}

func registerIdentityMetrics(store *tenantspg.Store, c clock.Clock) error {
	meter := otel.Meter(meterName)
	pending, err := meter.Int64ObservableGauge("kanri_identity_pending", metric.WithDescription("Tenants whose Kagi state is behind"))
	if err != nil {
		return fmt.Errorf("register kanri_identity_pending: %w", err)
	}
	oldest, err := meter.Float64ObservableGauge("kanri_identity_oldest_pending_seconds", metric.WithUnit("s"),
		metric.WithDescription("Age of the oldest tenant whose Kagi state is behind"))
	if err != nil {
		return fmt.Errorf("register kanri_identity_oldest_pending_seconds: %w", err)
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		count, age, readErr := store.ReadIdentityLag(ctx, c.Now())
		if readErr != nil {
			return readErr
		}
		o.ObserveInt64(pending, int64(count))
		o.ObserveFloat64(oldest, age.Seconds())
		return nil
	}, pending, oldest)
	return err
}
