package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestBadConfigurationExitsWithTwo(t *testing.T) {
	env := map[string]string{"DEMO_WEB_URL": "https://demo.example"} // no password
	var out, errOut bytes.Buffer
	if code := run(nil, func(k string) string { return env[k] }, &out, &errOut); code != 2 {
		t.Fatalf("exit = %d, want 2 (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "password") {
		t.Errorf("stderr = %q", errOut.String())
	}
	if code := run([]string{"-no-such-flag"}, func(string) string { return "" }, &out, &errOut); code != 2 {
		t.Errorf("unknown flag: exit = %d, want 2", code)
	}
}
