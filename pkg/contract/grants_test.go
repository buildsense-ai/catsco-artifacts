package contract_test

import (
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestNormalizeGrantMode(t *testing.T) {
	cases := []struct {
		name    string
		raw     contract.GrantMode
		want    contract.GrantMode
		wantErr bool
	}{
		{name: "empty defaults to pinned_session", raw: "", want: contract.GrantModePinnedSession},
		{name: "whitespace defaults to pinned_session", raw: "   \t\n ", want: contract.GrantModePinnedSession},
		{name: "pinned_session canonical", raw: contract.GrantModePinnedSession, want: contract.GrantModePinnedSession},
		{name: "follow_active canonical", raw: contract.GrantModeFollowActive, want: contract.GrantModeFollowActive},
		{name: "trimmed follow_active", raw: "  follow_active  ", want: contract.GrantModeFollowActive},
		{name: "trimmed pinned_session", raw: "\tpinned_session\n", want: contract.GrantModePinnedSession},
		{name: "invalid rejected", raw: "broadcast_all", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := contract.NormalizeGrantMode(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NormalizeGrantMode(%q): expected error, got %q", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeGrantMode(%q): unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeGrantMode(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
