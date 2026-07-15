package ui

import (
	"testing"
	"time"
)

func TestHumanizeAgo(t *testing.T) {
	now := time.Now()
	cases := []struct {
		ago  time.Duration
		want string
	}{
		{2 * time.Second, "just now"}, // only genuinely fresh events
		{4 * time.Second, "just now"},
		{6 * time.Second, "6s ago"}, // seconds granularity under a minute
		{42 * time.Second, "42s ago"},
		{90 * time.Second, "1m ago"},
		{3 * time.Hour, "3h ago"},
		{50 * time.Hour, "2d ago"},
	}
	for _, c := range cases {
		if got := humanizeAgo(now.Add(-c.ago)); got != c.want {
			t.Errorf("humanizeAgo(-%v) = %q, want %q", c.ago, got, c.want)
		}
	}
}
