package cmd

import (
	"testing"
	"time"
)

func TestHumanDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{150*time.Hour + 59*time.Minute, "6d 6h59m"},
		{26 * time.Hour, "1d 2h00m"},
		{3*time.Hour + 5*time.Minute, "3h05m"},
		{0, "0h00m"},
		{-time.Hour, "0h00m"}, // a passed reset never renders negative
	}
	for _, tc := range cases {
		if got := humanDuration(tc.d); got != tc.want {
			t.Errorf("humanDuration(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}
