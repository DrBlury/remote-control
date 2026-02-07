package reconnect

import (
	"math/rand"
	"testing"
	"time"
)

func TestBackoffGrowthAndCap(t *testing.T) {
	policy := NewPolicy(time.Second, 8*time.Second, 0, rand.New(rand.NewSource(1)))

	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{attempt: 0, want: time.Second},
		{attempt: 1, want: 2 * time.Second},
		{attempt: 2, want: 4 * time.Second},
		{attempt: 3, want: 8 * time.Second},
		{attempt: 4, want: 8 * time.Second},
		{attempt: 10, want: 8 * time.Second},
	}

	for _, tc := range cases {
		got := policy.Duration(tc.attempt)
		if got != tc.want {
			t.Fatalf("attempt %d: expected %v, got %v", tc.attempt, tc.want, got)
		}
	}
}

func TestBackoffJitterRange(t *testing.T) {
	policy := NewPolicy(time.Second, 16*time.Second, 0.25, rand.New(rand.NewSource(42)))

	for i := 0; i < 10; i++ {
		got := policy.Duration(2)
		min := time.Duration(float64(4*time.Second) * 0.75)
		max := time.Duration(float64(4*time.Second) * 1.25)
		if got < min || got > max {
			t.Fatalf("jittered value out of range: got %v, expected [%v, %v]", got, min, max)
		}
	}
}
