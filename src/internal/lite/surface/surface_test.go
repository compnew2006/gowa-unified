package surface

import "testing"

func TestEnabledMatrix(t *testing.T) {
	cases := []struct {
		name string
		env  string
		lite bool
		want bool
	}{
		{"lite default off", "", true, false},
		{"lite operator opt-in", "operator", true, true},
		{"lite operator padded/cased", " Operator ", true, true},
		{"lite typo fails closed", "operater", true, false},
		{"lite true is not opt-in", "true", true, false},
		{"no lite surface stays", "", false, true},
		{"no lite ignores env", "off", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvVar, tc.env)
			if got := Enabled(tc.lite); got != tc.want {
				t.Fatalf("Enabled(%v) with %s=%q = %v, want %v", tc.lite, EnvVar, tc.env, got, tc.want)
			}
			if got := OperatorEnabled(); got != (tc.env == "operator" || tc.env == " Operator ") {
				t.Fatalf("OperatorEnabled() with %q = %v", tc.env, got)
			}
		})
	}
}
