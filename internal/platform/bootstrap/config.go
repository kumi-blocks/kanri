package bootstrap

import (
	"errors"
	"fmt"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/accessaudit"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-auth/go/revocation"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"

	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kagi"
)

type Config struct {
	Database         postgres.Config
	Auth             auth.Config
	Revocation       revocation.Config
	Kagi             kagi.Config
	AccessAudit      accessaudit.Config
	PlatformTenantID string        `env:"KANRI_PLATFORM_TENANT_ID,notEmpty"`
	KafkaBrokers     []string      `env:"KAFKA_BROKERS"`
	Topic            string        `env:"KANRI_TOPIC" envDefault:"kanri.tenant.v1"`
	TopicReplication int16         `env:"KANRI_TOPIC_REPLICATION" envDefault:"3"`
	RelayInterval    time.Duration `env:"KANRI_RELAY_INTERVAL" envDefault:"1s"`
	CheckpointEvery  time.Duration `env:"KANRI_CHECKPOINT_EVERY" envDefault:"30s"`
	AuditEvery       time.Duration `env:"KANRI_TOPIC_AUDIT_EVERY" envDefault:"10m"`
	IdentityInterval time.Duration `env:"KANRI_IDENTITY_INTERVAL" envDefault:"1s"`
	DocsMode         string        `env:"API_DOCS_MODE" envDefault:"public"`
}

func (c Config) readPlatformTenant() (ids.UUID, error) {
	id, err := ids.Parse(c.PlatformTenantID)
	if err != nil || id.IsNil() {
		return ids.Nil, fmt.Errorf("KANRI_PLATFORM_TENANT_ID must be a UUID: %q", c.PlatformTenantID)
	}
	return id, nil
}

// checkInstallation follows Kagi: KUMI_INSTALLATION is required, and one that contradicts the rest stops the start. The
// Kagi of a customer has no route for the Kanri to call.
func (c Config) checkInstallation() error {
	switch {
	case c.Auth.Installation == "":
		return errors.New("KUMI_INSTALLATION is required: saas or byoc")
	case c.Auth.Installation == auth.InstallationBYOC && c.Kagi.URL != "":
		return errors.New("KAGI_URL is set with KUMI_INSTALLATION=byoc: only the Kanri of the SaaS applies tenants to Kagi")
	}
	return nil
}

func (c Config) checkWorker() error {
	var problems []error
	if len(c.KafkaBrokers) == 0 {
		problems = append(problems, errors.New("KAFKA_BROKERS is required to run the worker"))
	}
	if c.TopicReplication < 1 {
		problems = append(problems, fmt.Errorf("KANRI_TOPIC_REPLICATION is %d, want at least 1", c.TopicReplication))
	}
	if c.Topic == "" {
		problems = append(problems, fmt.Errorf("KANRI_TOPIC is empty, want %s", registry.DefaultTopic))
	}
	for name, d := range map[string]time.Duration{"KANRI_RELAY_INTERVAL": c.RelayInterval, "KANRI_CHECKPOINT_EVERY": c.CheckpointEvery,
		"KANRI_TOPIC_AUDIT_EVERY": c.AuditEvery, "KANRI_IDENTITY_INTERVAL": c.IdentityInterval} {
		if d <= 0 {
			problems = append(problems, fmt.Errorf("%s is %v, want a positive duration", name, d))
		}
	}
	return errors.Join(problems...)
}

func (c Config) checkAPI() error {
	switch c.DocsMode {
	case httpkit.DocsPublic, httpkit.DocsProtected, httpkit.DocsOff:
		return nil
	}
	return fmt.Errorf("API_DOCS_MODE is %q, want public, protected or off", c.DocsMode)
}
