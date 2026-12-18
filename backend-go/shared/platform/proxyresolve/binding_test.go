package proxyresolve

import "testing"

func TestAccountBindingEffective(t *testing.T) {
	cases := []struct {
		name   string
		bind   AccountBinding
		kind   BindingKind
		target string
		key    string
	}{
		{
			name: "ordinary none",
			bind: AccountBinding{AccountID: "a"},
			kind: BindingNone,
			key:  "a",
		},
		{
			name: "ordinary pool",
			bind: AccountBinding{AccountID: "a", ConfiguredPoolID: "pool1"},
			kind: BindingPool, target: "pool1", key: "a",
		},
		{
			name: "instance source pool wins over instance pool",
			bind: AccountBinding{
				AccountID: "inst", SourceAccountID: "src", SourcePoolID: "pool1", ConfiguredPoolID: "pool2",
			},
			kind: BindingPool, target: "pool1", key: "src",
		},
		{
			name: "instance own pool is ignored",
			bind: AccountBinding{
				AccountID: "inst", SourceAccountID: "src", ConfiguredPoolID: "pool1",
			},
			kind: BindingNone, key: "src",
		},
		{
			name: "instance source without pool is direct",
			bind: AccountBinding{
				AccountID: "inst", SourceAccountID: "src",
			},
			kind: BindingNone, key: "src",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, target := tc.bind.Effective()
			if kind != tc.kind || target != tc.target {
				t.Fatalf("Effective() = (%s, %q), want (%s, %q)", kind, target, tc.kind, tc.target)
			}
			if key := tc.bind.LeaseKey(); key != tc.key {
				t.Fatalf("LeaseKey() = %q, want %q", key, tc.key)
			}
		})
	}
}
