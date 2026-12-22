package domain

import (
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
)

// Date is a calendar day of a contract, YYYY-MM-DD, without a time zone.
type Date string

func ParseDate(raw string) (Date, error) {
	if _, err := time.Parse(time.DateOnly, raw); err != nil {
		return "", errs.Newf(errs.InvalidField, "date %q must be YYYY-MM-DD", raw)
	}
	return Date(raw), nil
}

// ComputeEndOfDay is the last second, in UTC, of the day that comes days after d.
func (d Date) ComputeEndOfDay(days int) (time.Time, error) {
	day, err := time.Parse(time.DateOnly, string(d))
	if err != nil {
		return time.Time{}, errs.Newf(errs.InvalidField, "date %q must be YYYY-MM-DD", string(d))
	}
	return day.AddDate(0, 0, days+1).Add(-time.Second), nil
}
