package cachesharing

import (
	"slices"
	"testing"
)

func TestScope(t *testing.T) {
	for _, tc := range []struct {
		share, org string
		want       []string
	}{
		{"all", "", []string{"share:all"}},
		{"all", "acme", []string{"share:all"}},
		{"organization", "acme", []string{"org:acme"}},
		{"organization", "", nil},
		{"", "acme", nil},
		{"team", "acme", nil},
	} {
		if got := scope(tc.share, tc.org); !slices.Equal(got, tc.want) {
			t.Errorf("scope(%q, %q) = %v, want %v", tc.share, tc.org, got, tc.want)
		}
	}
}
