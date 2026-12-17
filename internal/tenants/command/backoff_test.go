package command

import (
	"testing"
	"time"
)

func TestBackoffDoublesFromOneSecondUpToFiveMinutes(t *testing.T) {
	want := map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 3: 8 * time.Second, 8: 256 * time.Second, 9: 5 * time.Minute, 40: 5 * time.Minute}
	for attempts, d := range want {
		if got := computeBackoff(attempts); got != d {
			t.Errorf("computeBackoff(%d) = %v, want %v", attempts, got, d)
		}
	}
}
