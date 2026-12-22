package domain

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-license/go/license/licensetest"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

var (
	now     = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	starter = commercial.PlanVersion{PlanID: "starter", Version: 1, Products: map[string]commercial.ProductTerms{
		"kura": {ResourceLimits: map[string]int64{"ledgers": 5}},
	}}
	bigger = commercial.PlanVersion{PlanID: "starter", Version: 2, Products: map[string]commercial.ProductTerms{
		"kura": {ResourceLimits: map[string]int64{"ledgers": 500}},
	}}
)

func buildTenant(t *testing.T, kind tenancy.Kind, endsOn tenants.Date) tenants.Tenant {
	t.Helper()
	contract := tenants.Contract{Plan: starter}
	if endsOn != "" {
		contract.EndsOn = &endsOn
	}
	tenant := tenants.NewTenant(ids.NewV7(), "Acme", kind, contract, now.AddDate(0, -1, 0))
	if err := tenant.Activate(now.AddDate(0, -1, 0)); err != nil {
		t.Fatal(err)
	}
	return tenant
}

func mustDraft(t *testing.T, tenant tenants.Tenant) Draft {
	t.Helper()
	draft, err := BuildDraft(tenant, ids.NewV7(), now)
	if err != nil {
		t.Fatal(err)
	}
	return draft
}

func assertCode(t *testing.T, err error, want errs.Definition) {
	t.Helper()
	if !errs.HasCode(err, want) {
		t.Fatalf("error = %v, want %s", err, want.Code)
	}
}

func register(t *testing.T, issuer *licensetest.Issuer, tenant tenants.Tenant, claims license.License, at time.Time) (License, error) {
	t.Helper()
	token, err := ReadToken(issuer.BuildVerifier(t), string(issuer.Issue(t, claims)))
	if err != nil {
		t.Fatal(err)
	}
	return token.BuildLicense(tenant, "op-ana", " renewal ", at)
}

func readArchive(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range archive.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if out[f.Name], err = io.ReadAll(r); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestADraftIsOnlyWhatTheContractGives(t *testing.T) {
	tenant := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	draft := mustDraft(t, tenant)
	c := draft.Claims
	switch {
	case c.Customer != "Acme", c.DeploymentID != tenant.ID.String(), !slices.Equal(c.Products, []string{"kura"}), c.WarnDays != 60:
		t.Fatalf("claims = %+v", c)
	case !c.NotBefore.Equal(now), c.ExpiresAt.Format(time.RFC3339) != "2027-07-30T23:59:59Z":
		t.Fatalf("term = %v to %v, want 30 days past the contract", c.NotBefore, c.ExpiresAt)
	case c.RegistrySHA256 != license.HashRegistry(draft.TenantsFile):
		t.Fatal("the hash is not of the file")
	}
	records, err := registry.ParseFile(draft.TenantsFile)
	if err != nil || len(records) != 1 || records[0].TenantID != tenant.ID || bytes.Contains(draft.TenantsFile, []byte(`"kind"`)) ||
		!records[0].Extensions["kiroku"].AlwaysOn || !records[0].Extensions["nagare"].AlwaysOn {
		t.Fatalf("file = %s %v", draft.TenantsFile, err)
	}

	long := mustDraft(t, buildTenant(t, tenancy.KindBYOC, "2035-01-01"))
	if want := now.AddDate(0, 13, 0); !long.Claims.ExpiresAt.Equal(want) {
		t.Fatalf("expires at %v, want at most 13 months: %v", long.Claims.ExpiresAt, want)
	}
}

func TestTheLicenseOfOurSaaSHasNoFile(t *testing.T) {
	draft := mustDraft(t, tenants.NewPlatformTenant(ids.NewV7(), now))
	if draft.TenantsFile != nil || draft.Claims.RegistrySHA256 != "" || !slices.Equal(draft.Claims.Products, commercial.SoldProducts) {
		t.Fatalf("draft = %+v", draft)
	}
	raw, err := draft.BuildArchive()
	if err != nil {
		t.Fatal(err)
	}
	if names := slices.Collect(maps.Keys(readArchive(t, raw))); !slices.Equal(names, []string{ClaimsFileName}) {
		t.Fatalf("files = %v", names)
	}
}

func TestWhatHasNoContractHasNoDraft(t *testing.T) {
	saas := buildTenant(t, tenancy.KindSaaS, "")
	suspended := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	if err := suspended.Suspend(tenants.ReasonPayment, now); err != nil {
		t.Fatal(err)
	}
	empty := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	if _, err := empty.ChangeContract(tenants.Contract{Plan: commercial.PlanVersion{PlanID: "empty", Version: 1}, EndsOn: empty.ContractEndsOn}, now); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		tenant tenants.Tenant
		want   errs.Definition
	}{
		"saas":                        {saas, tenants.ErrTenantKindNotSupported},
		"suspended":                   {suspended, tenants.ErrInvalidTransition},
		"no product":                  {empty, ErrContractMismatch},
		"contract and grace are over": {buildTenant(t, tenancy.KindBYOC, "2026-12-10"), ErrContractMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := BuildDraft(tc.tenant, ids.NewV7(), now)
			assertCode(t, err, tc.want)
		})
	}
	if _, err := BuildDraft(buildTenant(t, tenancy.KindBYOC, "2026-12-11"), ids.NewV7(), now); err != nil {
		t.Fatalf("inside the grace: %v", err)
	}
}

func TestRegisterKeepsTheBytes(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	tenant := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	draft := mustDraft(t, tenant)
	raw := issuer.Issue(t, draft.Claims)
	token, err := ReadToken(issuer.BuildVerifier(t), "\n"+string(raw)+"\n\n")
	if err != nil {
		t.Fatal(err)
	}
	l, err := token.BuildLicense(tenant, "op-ana", " renewal ", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if l.KeyID != issuer.KeyID() || l.Reason != "renewal" || l.Origin != OriginRegistered || l.TenantID != tenant.ID || l.ID.String() != draft.Claims.ID {
		t.Fatalf("license = %+v", l)
	}
	archive, err := l.BuildPackage()
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, archive)
	if len(files) != 2 || !bytes.Equal(files[TenantsFileName], draft.TenantsFile) || string(files[LicenseFileName]) != strings.TrimSpace(string(raw))+"\n" {
		t.Fatalf("package = %q", files)
	}
	verified, err := issuer.BuildVerifier(t).Verify(files[LicenseFileName])
	if err != nil || verified.RegistrySHA256 != license.HashRegistry(files[TenantsFileName]) {
		t.Fatalf("installed license = %+v %v", verified, err)
	}
}

// TestAnOperatorNeverLicensesWhatIsNotContracted signs, with a key the products trust, everything that is not the
// draft of the contract.
func TestAnOperatorNeverLicensesWhatIsNotContracted(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	tenant := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	other := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	for name, change := range map[string]func(*license.License){
		"another product":          func(l *license.License) { l.Products = []string{"kura", "mado"} },
		"another customer":         func(l *license.License) { l.Customer = "Other" },
		"another tenant":           func(l *license.License) { l.DeploymentID = other.ID.String() },
		"a longer term":            func(l *license.License) { l.ExpiresAt = l.ExpiresAt.Add(time.Second) },
		"no warning":               func(l *license.License) { l.WarnDays = 1 },
		"the file of another":      func(l *license.License) { l.RegistrySHA256 = license.HashRegistry(mustDraft(t, other).TenantsFile) },
		"no file":                  func(l *license.License) { l.RegistrySHA256 = "" },
		"a volume":                 func(l *license.License) { l.ContractedVolume = map[string]int64{"transactions": 1} },
		"an id of no draft":        func(l *license.License) { l.ID = "lic-1" },
		"an old start":             func(l *license.License) { l.NotBefore = now.Add(-8 * 24 * time.Hour) },
		"a start in the future":    func(l *license.License) { l.NotBefore = now.Add(time.Hour) },
		"a fraction in the start":  func(l *license.License) { l.NotBefore = now.Add(time.Millisecond) },
		"a start with another end": func(l *license.License) { l.NotBefore = now.Add(-time.Hour); l.ExpiresAt = now.AddDate(0, 13, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			claims := mustDraft(t, tenant).Claims
			change(&claims)
			_, err := register(t, issuer, tenant, claims, now)
			assertCode(t, err, ErrContractMismatch)
		})
	}

	draft := mustDraft(t, tenant)
	for name, change := range map[string]func(*tenants.Tenant) error{
		"contract with other limits": func(c *tenants.Tenant) error {
			_, err := c.ChangeContract(tenants.Contract{Plan: bigger, EndsOn: c.ContractEndsOn}, now)
			return err
		},
		"contract with another end": func(c *tenants.Tenant) error {
			_, err := c.ChangeContract(tenants.Contract{Plan: starter, EndsOn: new(tenants.Date("2027-03-31"))}, now)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := tenant
			changed.Extensions = maps.Clone(tenant.Extensions)
			if err := change(&changed); err != nil {
				t.Fatal(err)
			}
			_, err := register(t, issuer, changed, draft.Claims, now)
			assertCode(t, err, ErrContractMismatch)
		})
	}

	_, err := register(t, issuer, other, draft.Claims, now)
	assertCode(t, err, ErrContractMismatch)
	_, err = register(t, issuer, buildTenant(t, tenancy.KindSaaS, ""), draft.Claims, now)
	assertCode(t, err, tenants.ErrTenantKindNotSupported)
	suspended := tenant
	if err = suspended.Suspend(tenants.ReasonFraud, now); err != nil {
		t.Fatal(err)
	}
	_, err = register(t, issuer, suspended, draft.Claims, now)
	assertCode(t, err, tenants.ErrInvalidTransition)
}

// signPayload signs any payload, which license.Issue does not do.
func signPayload(t *testing.T, issuer *licensetest.Issuer, header string, payload []byte) string {
	t.Helper()
	input := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	signature, err := issuer.Sign(t.Context(), []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func TestAClaimNobodyKnowsIsRefused(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	tenant := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	draft := mustDraft(t, tenant)
	header, _, _ := strings.Cut(string(issuer.Issue(t, draft.Claims)), ".")
	payload, err := json.Marshal(draft.Claims)
	if err != nil {
		t.Fatal(err)
	}
	extra := append(bytes.TrimSuffix(payload, []byte("}")), []byte(`,"plugins":["mado"]}`)...)
	token, err := ReadToken(issuer.BuildVerifier(t), signPayload(t, issuer, header, extra))
	if err != nil {
		t.Fatal(err)
	}
	_, err = token.BuildLicense(tenant, "op-ana", "x", now)
	assertCode(t, err, ErrContractMismatch)
}

func TestATokenOfAnotherKeyIsRejected(t *testing.T) {
	issuer, stranger := licensetest.NewIssuer(t), licensetest.NewIssuer(t)
	claims := mustDraft(t, buildTenant(t, tenancy.KindBYOC, "2027-06-30")).Claims
	good := string(issuer.Issue(t, claims))
	parts := strings.Split(good, ".")
	other := claims
	other.Products = []string{"mado"}
	swapped := strings.Split(string(issuer.Issue(t, other)), ".")
	for name, raw := range map[string]string{
		"another key": string(stranger.Issue(t, claims)), "empty": "", "not a token": "abc", "two parts": parts[0] + "." + parts[1],
		"another payload": parts[0] + "." + swapped[1] + "." + parts[2],
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadToken(issuer.BuildVerifier(t), raw)
			assertCode(t, err, ErrTokenRejected)
		})
	}
}

func TestStateAndContractOfALicense(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	tenant := buildTenant(t, tenancy.KindBYOC, "2027-06-30")
	l, err := register(t, issuer, tenant, mustDraft(t, tenant).Claims, now)
	if err != nil {
		t.Fatal(err)
	}
	expiry := l.Claims.ExpiresAt
	for _, tc := range []struct {
		at   time.Time
		want State
	}{{now, StateActive}, {expiry.AddDate(0, 0, -60), StateExpiring}, {expiry.Add(-time.Second), StateExpiring}, {expiry, StateExpired}} {
		if got := l.Describe(tenant, tc.at); got.State != tc.want || !got.MatchesContract {
			t.Errorf("at %v = %s %v, want %s", tc.at, got.State, got.MatchesContract, tc.want)
		}
	}

	check := func(step string, want bool) {
		t.Helper()
		if got := l.Describe(tenant, now).MatchesContract; got != want {
			t.Fatalf("%s: matches_contract = %v", step, got)
		}
	}
	if err = tenant.Suspend(tenants.ReasonPayment, now); err != nil {
		t.Fatal(err)
	}
	check("suspended", false)
	if err = tenant.Reactivate(now); err != nil {
		t.Fatal(err)
	}
	check("reactivated, two versions later", true)
	if _, err = tenant.ChangeContract(tenants.Contract{Plan: starter, EndsOn: new(tenants.Date("2028-06-30"))}, now); err != nil {
		t.Fatal(err)
	}
	check("renewed", false)
	if _, err = tenant.ChangeContract(tenants.Contract{Plan: bigger, EndsOn: l.ContractEndsOn}, now); err != nil {
		t.Fatal(err)
	}
	check("other limits", false)

	superseded := l
	superseded.SupersededBy = new(ids.NewV7())
	assertCode(t, superseded.CheckAvailable(), ErrLicenseNotAvailable)
	assertCode(t, superseded.Cancel("op-ana", "x", now), ErrLicenseNotAvailable)
	if err = l.Cancel("op-ana", " wrong ", now); err != nil || l.readState(expiry) != StateCancelled || *l.CancelReason != "wrong" {
		t.Fatalf("cancelled = %+v %v", l, err)
	}
	assertCode(t, l.CheckAvailable(), ErrLicenseNotAvailable)
	assertCode(t, l.Cancel("op-ana", "x", now), ErrLicenseNotAvailable)
	assertCode(t, ValidateReason("  "), errs.InvalidField)
}

func signWithCLI(t *testing.T, binary string, key []byte, draft Draft) []byte {
	t.Helper()
	raw, err := draft.BuildArchive()
	if err != nil {
		t.Fatal(err)
	}
	draftPath, tokenPath := filepath.Join(t.TempDir(), "draft.zip"), filepath.Join(t.TempDir(), LicenseFileName)
	if err = os.WriteFile(draftPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "sign", "-draft", draftPath, "-out", tokenPath, "-key-stdin")
	cmd.Stdin = bytes.NewReader(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sign: %v: %s", err, out)
	}
	signed, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// TestTheCLISignsTheDraft takes a draft to the kumi-license binary of KUMI_LICENSE_CLI and registers what it signs.
func TestTheCLISignsTheDraft(t *testing.T) {
	binary := os.Getenv("KUMI_LICENSE_CLI")
	if binary == "" {
		t.Skip("KUMI_LICENSE_CLI has no kumi-license binary")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	kid, err := keys.BuildKeyID(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := license.NewVerifier(license.TrustedKeys{kid: &key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	for name, tenant := range map[string]tenants.Tenant{
		"byoc": buildTenant(t, tenancy.KindBYOC, "2027-06-30"), "platform": tenants.NewPlatformTenant(ids.NewV7(), now),
	} {
		t.Run(name, func(t *testing.T) {
			signed := signWithCLI(t, binary, der, mustDraft(t, tenant))
			token, err := ReadToken(verifier, string(signed))
			if err != nil {
				t.Fatal(err)
			}
			l, err := token.BuildLicense(tenant, "op-ana", "first", now.Add(time.Minute))
			if err != nil || l.KeyID != kid {
				t.Fatalf("license = %+v %v", l, err)
			}
		})
	}
}
