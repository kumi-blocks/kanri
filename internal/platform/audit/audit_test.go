package audit

import (
	"slices"
	"testing"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
)

func TestTheTrailsOfAnAct(t *testing.T) {
	platform, customer := ids.NewV7(), ids.NewV7()
	log := Log{Platform: platform}
	operator := Actor{Subject: "op-ana", ClientID: "console", TenantID: platform, Caller: auth.CallerOperator, Name: "Ana", MFA: true}
	person := Actor{Subject: "user-1", ClientID: "console", TenantID: customer, Caller: auth.CallerPerson, Name: "Customer"}
	both := []ids.UUID{customer, platform}
	const clientIP = "203.0.113.9"
	ctx := auth.WithClientIP(t.Context(), clientIP)
	for name, tc := range map[string]struct {
		entry       Entry
		trails      []ids.UUID
		hasOperator bool
		label       string
		ownLabel    string
		clientIP    string
	}{
		"operator on a customer":              {Entry{Actor: operator, TenantID: customer}, both, true, "Ana", "", clientIP},
		"operator on a plan":                  {Entry{Actor: operator}, []ids.UUID{platform}, false, "Ana", "", clientIP},
		"operator on the platform":            {Entry{Actor: operator, TenantID: platform}, []ids.UUID{platform}, false, "Ana", "", clientIP},
		"customer on its own":                 {Entry{Actor: person, TenantID: customer}, []ids.UUID{customer}, false, "", "Customer", ""},
		"customer that downloads its license": {Entry{Actor: person, TenantID: customer, OfPlatform: true}, both, false, "", "Customer", ""},
		"worker on a customer":                {Entry{Actor: System, TenantID: customer}, []ids.UUID{customer}, false, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := log.listTrails(tc.entry); !slices.Equal(got, tc.trails) {
				t.Errorf("trails = %v, want %v", got, tc.trails)
			}
			if got := log.buildOperator(tc.entry); (got != nil) != tc.hasOperator {
				t.Errorf("operator block = %+v", got)
			}
			if got := log.readLabel(tc.entry, platform); got != tc.label {
				t.Errorf("label in the platform trail = %q, want %q", got, tc.label)
			}
			if got := log.readLabel(tc.entry, customer); got != tc.ownLabel {
				t.Errorf("label in the trail of the customer = %q, want %q", got, tc.ownLabel)
			}
			if got := log.readClientIP(ctx, tc.entry, platform); got != tc.clientIP {
				t.Errorf("address in the platform trail = %q, want %q", got, tc.clientIP)
			}
			if got := log.readClientIP(ctx, tc.entry, customer); got != clientIP {
				t.Errorf("address in the trail of the customer = %q, want %q", got, clientIP)
			}
		})
	}
}
