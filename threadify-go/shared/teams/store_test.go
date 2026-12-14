package teams

import "testing"

func TestDefaultName(t *testing.T) {
	for _, tc := range []struct{ company, want string }{
		{" ", "Default"},
		{"owner@example.test", "Default"},
		{"Threadify owner+demo@example.test", "Default"},
		{"Operations <owner@example.test> Team", "Default"},
		{"  Acme Logistics  ", "Acme Logistics"},
		{"Support @ HQ", "Support @ HQ"},
	} {
		if got := DefaultName(tc.company); got != tc.want {
			t.Errorf("DefaultName(%q) = %q, want %q", tc.company, got, tc.want)
		}
	}
}
