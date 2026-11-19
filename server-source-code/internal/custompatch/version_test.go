package custompatch

import "testing"

func TestIsCapableAgentVersion(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		v    *string
		want bool
	}{
		{nil, false},
		{s(""), false},
		{s("2.1.8"), false},
		{s("2.1.9"), false},
		{s("2.1.9-rc.1"), false},
		{s("2.1.9-custom"), false},
		{s("2.1.9-custom.0"), false},
		{s("2.1.9-custom.x"), false},
		{s("2.1.9-custom.1"), true},
		{s("v2.1.9-custom.3"), true},
		{s("2.1.10-custom.1"), true},
		{s("2.1.9-custom.2+abc"), true},
		{s(" 2.1.9-custom.1 "), true},
	}
	for _, c := range cases {
		name := "nil"
		if c.v != nil {
			name = *c.v
		}
		if got := IsCapableAgentVersion(c.v); got != c.want {
			t.Errorf("IsCapableAgentVersion(%q) = %v, want %v", name, got, c.want)
		}
	}
}

func TestCanRebootAgentVersion(t *testing.T) {
	v := func(s string) *string { return &s }
	cases := map[string]bool{
		"2.1.8": false, "2.1.9-custom.1": false, "2.1.9-custom.2": true,
		"2.1.9-custom.10": true, "2.1.10-custom.2": true, "2.1.9": false, "2.1.9-custom.x": false,
	}
	for in, want := range cases {
		if got := CanRebootAgentVersion(v(in)); got != want {
			t.Errorf("CanRebootAgentVersion(%s) = %v, want %v", in, got, want)
		}
	}
	if CanRebootAgentVersion(nil) {
		t.Error("nil must not be capable")
	}
}
