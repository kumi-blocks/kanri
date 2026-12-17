package domain

import (
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
)

// CloseRequestTTL is how long a close request waits for the second operator.
const CloseRequestTTL = 24 * time.Hour

// CloseRequest is the first of the two operators who close a tenant (ADR 09, U5).
type CloseRequest struct {
	TenantID    ids.UUID  `json:"tenant_id"`
	RequestedBy string    `json:"requested_by"`
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func NewCloseRequest(tenantID ids.UUID, by, reason string, now time.Time) (CloseRequest, error) {
	if strings.TrimSpace(reason) == "" || len(reason) > 500 {
		return CloseRequest{}, errs.New(errs.InvalidField, "close reason must have 1 to 500 characters")
	}
	return CloseRequest{TenantID: tenantID, RequestedBy: by, Reason: strings.TrimSpace(reason), RequestedAt: now, ExpiresAt: now.Add(CloseRequestTTL)}, nil
}

func (r CloseRequest) IsOpen(now time.Time) bool {
	return now.Before(r.ExpiresAt)
}

func (r CloseRequest) CheckApprover(subject string, now time.Time) error {
	switch {
	case !r.IsOpen(now):
		return errs.New(ErrCloseNotApproved, "the close request expired, ask again")
	case subject == "" || subject == r.RequestedBy:
		return errs.New(ErrCloseNotApproved, "the close request needs a second operator")
	}
	return nil
}
