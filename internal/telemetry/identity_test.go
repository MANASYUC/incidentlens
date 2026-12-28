package telemetry

import "testing"

func TestServiceKey(t *testing.T) {
	for _, c := range []struct{ service, env, want string }{
		{"checkout", "", "checkout"},
		{"checkout", "production", "checkout"},
		{"checkout", "prod", "checkout"},
		{"checkout", "staging", "checkout@staging"},
	} {
		got := ServiceKey(c.service, c.env)
		if got != c.want {
			t.Errorf("ServiceKey(%q, %q) = %q, want %q", c.service, c.env, got, c.want)
		}
		if !ValidServiceKey(got) {
			t.Errorf("%q is not a valid key", got)
		}
	}
	if s, env := SplitServiceKey("checkout@staging"); s != "checkout" || env != "staging" {
		t.Errorf("split = %q, %q", s, env)
	}
	if s, env := SplitServiceKey("checkout"); s != "checkout" || env != "" {
		t.Errorf("split = %q, %q", s, env)
	}
	for _, bad := range []string{"", "@staging", "checkout@", "a@b@c", "Checkout", "a b"} {
		if ValidServiceKey(bad) {
			t.Errorf("ValidServiceKey(%q) = true", bad)
		}
	}
}
