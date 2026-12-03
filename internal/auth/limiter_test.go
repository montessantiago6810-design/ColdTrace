package auth

import (
	"testing"
	"time"
)

func TestLoginLimiter(t *testing.T) {
	now := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	l := NewLoginLimiter(3, 15*time.Minute, func() time.Time { return now })

	for range 3 {
		if ok, _ := l.Allowed("a@x"); !ok {
			t.Fatal("blocked before the limit")
		}
		l.Failed("a@x")
	}
	ok, wait := l.Allowed("a@x")
	if ok || wait != 15*time.Minute {
		t.Fatalf("after 3 failures: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.Allowed("b@x"); !ok {
		t.Fatal("other keys are independent")
	}
	now = now.Add(15 * time.Minute)
	if ok, _ := l.Allowed("a@x"); !ok {
		t.Fatal("window did not reset")
	}
	l.Failed("a@x")
	l.Succeeded("a@x")
	l.Failed("a@x")
	l.Failed("a@x")
	if ok, _ := l.Allowed("a@x"); !ok {
		t.Fatal("success did not clear failures")
	}
}
