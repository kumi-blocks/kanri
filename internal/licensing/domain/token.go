package domain

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-license/go/license"

	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	// MaxDraftAge and MaxClockAhead bound the not_before of a token: the time to take a draft to the offline key and back.
	MaxDraftAge   = 7 * 24 * time.Hour
	MaxClockAhead = 5 * time.Minute
)

// SignedToken is a token whose signature a trusted key made. What it says was not compared with any contract yet.
type SignedToken struct {
	claims  license.License
	payload []byte
	token   []byte
}

func ReadToken(verifier *license.Verifier, raw string) (SignedToken, error) {
	raw = strings.TrimSpace(raw)
	claims, err := verifier.Verify([]byte(raw))
	if err != nil {
		return SignedToken{}, errs.Wrap(ErrTokenRejected, err, err.Error())
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(raw, ".")[1])
	if err != nil {
		return SignedToken{}, errs.Wrap(ErrTokenRejected, err, "malformed payload")
	}
	return SignedToken{claims: claims, payload: payload, token: []byte(raw + "\n")}, nil
}

// BuildLicense makes the license again from the contract of t, read from the database, and refuses a token that says
// anything else. Only the id and the start come from the token (ADR 39 section 6).
func (s SignedToken) BuildLicense(t tenants.Tenant, by, reason string, now time.Time) (License, error) {
	id, err := ids.Parse(s.claims.ID)
	if err != nil || id.IsNil() {
		return License{}, errs.Newf(ErrContractMismatch, "license_id %q is not the one of a draft", s.claims.ID)
	}
	notBefore := s.claims.NotBefore.UTC().Truncate(time.Second)
	if notBefore.Before(now.Add(-MaxDraftAge)) || notBefore.After(now.Add(MaxClockAhead)) {
		return License{}, errs.Newf(ErrContractMismatch, "not_before %s is not of a recent draft, take another one", s.claims.NotBefore.Format(time.RFC3339))
	}
	want, err := buildDraft(t, id, notBefore, now)
	if err != nil {
		return License{}, err
	}
	if err = s.checkClaims(want.Claims); err != nil {
		return License{}, err
	}
	return License{
		ID: id, TenantID: t.ID, KeyID: s.claims.KeyID, Claims: want.Claims, Token: s.token, TenantsFile: want.TenantsFile,
		ContractEndsOn: t.ContractEndsOn, Origin: OriginRegistered, Reason: strings.TrimSpace(reason), CreatedBy: by, CreatedAt: now,
	}, nil
}

// checkClaims names what differs, and then compares the bytes: a claim this version does not know is refused too.
func (s SignedToken) checkClaims(want license.License) error {
	got := s.claims
	var differ []string
	for name, same := range map[string]bool{
		"license_id": got.ID == want.ID, "customer": got.Customer == want.Customer, "deployment_id": got.DeploymentID == want.DeploymentID,
		"products": slices.Equal(got.Products, want.Products), "not_before": got.NotBefore.Equal(want.NotBefore),
		"expires_at": got.ExpiresAt.Equal(want.ExpiresAt), "warn_days": got.WarnDays == want.WarnDays,
		"registry_sha256": got.RegistrySHA256 == want.RegistrySHA256, "contracted_volume": len(got.ContractedVolume) == 0,
	} {
		if !same {
			differ = append(differ, name)
		}
	}
	if len(differ) > 0 {
		slices.Sort(differ)
		return errs.Newf(ErrContractMismatch, "%s: not what the contract gives now, take another draft", strings.Join(differ, ", "))
	}
	expected, err := json.Marshal(want)
	if err != nil {
		return fmt.Errorf("licensing: encode claims: %w", err)
	}
	if !bytes.Equal(expected, s.payload) {
		return errs.New(ErrContractMismatch, "the token has claims the draft did not have, take another draft")
	}
	return nil
}
