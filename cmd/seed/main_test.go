package main

import "testing"

func TestSeedAllowed(t *testing.T) {
	cases := []struct {
		env          string
		allowStaging bool
		ok           bool
	}{
		{"local", false, true},
		{"test", false, true},
		{"local", true, true},
		{"staging", false, false},
		{"staging", true, true},
		{"production", false, false},
		{"production", true, false},
	}
	for _, c := range cases {
		if err := seedAllowed(c.env, c.allowStaging); (err == nil) != c.ok {
			t.Errorf("seedAllowed(%q, %v) = %v, want ok=%v", c.env, c.allowStaging, err, c.ok)
		}
	}
}
