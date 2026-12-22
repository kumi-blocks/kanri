package domain

import (
	"bytes"
	"slices"
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"

	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

// OriginRegistered is a license signed offline from a draft and registered here (ADR 39 section 3, phase A).
const OriginRegistered = "registered"

type State string

const (
	StateActive     State = "active"
	StateExpiring   State = "expiring"
	StateExpired    State = "expired"
	StateSuperseded State = "superseded"
	StateCancelled  State = "cancelled"
)

// License is one license in the history of a tenant. Token and TenantsFile are the exact bytes the customer installs.
type License struct {
	ID             ids.UUID        `json:"id"`
	TenantID       ids.UUID        `json:"tenant_id"`
	KeyID          string          `json:"kid"`
	Claims         license.License `json:"claims"`
	Token          []byte          `json:"-"`
	TenantsFile    []byte          `json:"-"`
	ContractEndsOn *tenants.Date   `json:"contract_ends_on"`
	Origin         string          `json:"origin"`
	Reason         string          `json:"reason"`
	CreatedBy      string          `json:"created_by"`
	CreatedAt      time.Time       `json:"created_at"`
	SupersededBy   *ids.UUID       `json:"superseded_by"`
	CancelledAt    *time.Time      `json:"cancelled_at"`
	CancelledBy    *string         `json:"cancelled_by"`
	CancelReason   *string         `json:"cancel_reason"`
}

// View is a license at an instant, compared with the contract the tenant has then.
type View struct {
	License
	State           State `json:"state"`
	MatchesContract bool  `json:"matches_contract"`
}

func ValidateReason(reason string) error {
	if n := strings.TrimSpace(reason); n == "" || len(n) > 500 {
		return errs.New(errs.InvalidField, "reason must have 1 to 500 characters")
	}
	return nil
}

// CheckAvailable refuses a license that is only history: it cannot be downloaded nor cancelled.
func (l License) CheckAvailable() error {
	switch {
	case l.CancelledAt != nil:
		return errs.Newf(ErrLicenseNotAvailable, "license %s was cancelled", l.ID)
	case l.SupersededBy != nil:
		return errs.Newf(ErrLicenseNotAvailable, "license %s was superseded by %s", l.ID, l.SupersededBy)
	}
	return nil
}

// Cancel changes the history and blocks the download. The installed file stays good until it expires: there is no
// revocation offline (ADR 39 section 5).
func (l *License) Cancel(by, reason string, now time.Time) error {
	if err := l.CheckAvailable(); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	l.CancelledAt, l.CancelledBy, l.CancelReason = &now, &by, &reason
	return nil
}

func (l License) readState(now time.Time) State {
	switch {
	case l.CancelledAt != nil:
		return StateCancelled
	case l.SupersededBy != nil:
		return StateSuperseded
	case !now.Before(l.Claims.ExpiresAt):
		return StateExpired
	case !now.Before(l.Claims.ExpiresAt.AddDate(0, 0, -l.Claims.WarnDays)):
		return StateExpiring
	}
	return StateActive
}

func (l License) Describe(t tenants.Tenant, now time.Time) View {
	return View{License: l, State: l.readState(now), MatchesContract: l.matchesContract(t)}
}

// matchesContract compares what the license gives with the contract of now. The version, the plan and the time of the
// record change without changing what is given, so they do not count.
func (l License) matchesContract(t tenants.Tenant) bool {
	sameEnd := (l.ContractEndsOn == nil) == (t.ContractEndsOn == nil) &&
		(l.ContractEndsOn == nil || *l.ContractEndsOn == *t.ContractEndsOn)
	if !sameEnd || !slices.Equal(l.Claims.Products, listProducts(t)) {
		return false
	}
	if l.TenantsFile == nil {
		return true
	}
	records, err := registry.ParseFile(l.TenantsFile)
	if err != nil || len(records) != 1 {
		return false
	}
	given, errGiven := encodeTerms(records[0])
	contracted, errContracted := encodeTerms(t.BuildFileRecord())
	return errGiven == nil && errContracted == nil && bytes.Equal(given, contracted)
}

func encodeTerms(record registry.Record) ([]byte, error) {
	record.Version, record.Plan, record.UpdatedAt = 1, nil, time.Time{}
	return registry.EncodeFile([]registry.Record{record})
}
