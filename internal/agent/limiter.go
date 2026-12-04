package agent

import (
	"sync"
	"time"
)

type loginEntry struct {
	failures int
	lockedAt time.Time
}

// loginLimiter locks an IP for five minutes after five failed passwords.
type loginLimiter struct {
	mu      sync.Mutex
	entries map[string]*loginEntry
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{entries: make(map[string]*loginEntry)}
}

func (l *loginLimiter) allowed(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[ip]
	if e == nil || e.lockedAt.IsZero() {
		return true, 0
	}
	if time.Since(e.lockedAt) >= 5*time.Minute {
		delete(l.entries, ip)
		return true, 0
	}
	return false, 5*time.Minute - time.Since(e.lockedAt)
}

func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[ip]
	if e == nil {
		e = &loginEntry{}
		l.entries[ip] = e
	}
	e.failures++
	if e.failures >= 5 {
		e.lockedAt = time.Now()
		e.failures = 0
	}
}

func (l *loginLimiter) success(ip string) {
	l.mu.Lock()
	delete(l.entries, ip)
	l.mu.Unlock()
}
