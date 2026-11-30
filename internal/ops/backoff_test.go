package ops

import (
	"testing"
	"time"
)

func TestDelayGrowsAndCaps(t *testing.T) {
	cases := []struct {
		attempt  int
		min, max time.Duration
	}{
		{1, 1 * time.Second, 2 * time.Second},
		{2, 2 * time.Second, 3 * time.Second},
		{3, 4 * time.Second, 5 * time.Second},
		{5, 16 * time.Second, 17 * time.Second},
		{6, 30 * time.Second, 31 * time.Second},
		{40, 30 * time.Second, 31 * time.Second},
	}
	for _, c := range cases {
		for i := 0; i < 20; i++ {
			d := delay(c.attempt)
			if d < c.min || d >= c.max {
				t.Fatalf("attempt %d: delay %v outside [%v, %v)", c.attempt, d, c.min, c.max)
			}
		}
	}
}
