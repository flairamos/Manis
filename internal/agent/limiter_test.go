package agent

import "testing"

func TestLoginLimiter(t *testing.T) {
	l := newLoginLimiter()
	ip := "203.0.113.5"
	for i := 0; i < 4; i++ {
		l.fail(ip)
	}
	if ok, _ := l.allowed(ip); !ok {
		t.Fatal("locked before five failures")
	}
	l.fail(ip)
	if ok, wait := l.allowed(ip); ok || wait <= 0 {
		t.Fatal("not locked after five failures")
	}
	l.success(ip)
	if ok, _ := l.allowed(ip); !ok {
		t.Fatal("success did not clear lock")
	}
}
