package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Login rate limiting (audit L-06). Password/passcode guessing was
// unbounded; attempts are now capped per fixed window:
//
//   - per username: 10 attempts / 15 minutes. Usernames
//     are globally unique (not per-tenant), so the key needs no
//     tenant component and cannot leak cross-tenant existence: an
//     unknown username is keyed and limited exactly like a real one.
//     This is the anchor key — it holds even when every client
//     arrives from one proxy IP, and even if the client IP is
//     spoofed (TrustProxy is on in rest.go; trusted-proxy hardening
//     is audit L-27, separate). A successful login clears the key,
//     so a legitimate user is never locked out for longer than the
//     remainder of one window after 10 failures.
//   - per client IP: 30 failed attempts / 15 minutes,
//     catching credential stuffing across many usernames from one
//     source. The limit is higher because a branch NAT / reverse
//     proxy collapses many legitimate users onto one IP. Successful
//     logins refund their reservation, so only failures accumulate.
//   - setup passcode: 5 attempts / 15 minutes, keyed
//     globally AND per IP. Setup is a one-time bootstrap, so a
//     global cap is safe (worst case the real first setup waits out
//     one window) and it holds even if IPs are spoofed/rotated.
//
// The limiter is in-memory: a process restart resets all counters.
// Acceptable for the single-binary deployment; the window is short
// enough that restart-resetting is not a practical guessing channel.
//
// Attempts are reserved (counted) BEFORE the credential check, under
// one lock, so a concurrent burst cannot slip past the cap while
// bcrypt compares are still in flight. Blocked attempts are not
// counted and do not extend the window.
const (
	defaultLoginUserLimit = 10
	defaultLoginIPLimit   = 30
	defaultSetupLimit     = 5
	defaultLoginWindow    = 15 * time.Minute
)

// RateLimitError is returned when a credential-checking endpoint
// (login, setup) exceeds its attempt cap. RetryAfter is how long
// until the current window ends.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("lite service: too many attempts, retry after %s",
		e.RetryAfter.Round(time.Second))
}

// limitKey is one capped counter: attempts against key within the
// window may not exceed limit.
type limitKey struct {
	key   string
	limit int
}

type limitEntry struct {
	count       int
	windowStart time.Time
}

// attemptLimiter is a fixed-window, in-memory attempt counter.
type attemptLimiter struct {
	mu      sync.Mutex
	entries map[string]*limitEntry
	window  time.Duration
	now     func() time.Time // seam for tests
}

func newAttemptLimiter(window time.Duration) *attemptLimiter {
	return &attemptLimiter{
		entries: make(map[string]*limitEntry),
		window:  window,
		now:     time.Now,
	}
}

// reserve counts one attempt against every key atomically. If any
// key is already at its limit in the current window, nothing is
// counted and the returned error carries the longest wait.
func (l *attemptLimiter) reserve(keys []limitKey) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.pruneLocked(now)
	var retryAfter time.Duration
	for _, k := range keys {
		e := l.entries[k.key]
		if e == nil || !now.Before(e.windowStart.Add(l.window)) {
			continue // no entry, or window expired: attempt allowed
		}
		if e.count >= k.limit {
			if wait := e.windowStart.Add(l.window).Sub(now); wait > retryAfter {
				retryAfter = wait
			}
		}
	}
	if retryAfter > 0 {
		return &RateLimitError{RetryAfter: retryAfter}
	}
	for _, k := range keys {
		e := l.entries[k.key]
		if e == nil || !now.Before(e.windowStart.Add(l.window)) {
			e = &limitEntry{windowStart: now}
			l.entries[k.key] = e
		}
		e.count++
	}
	return nil
}

// refund returns one previously reserved attempt (e.g. a successful
// login's IP reservation: only failures should accumulate there).
func (l *attemptLimiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entries[key]; e != nil && e.count > 0 {
		e.count--
	}
}

// reset clears a key entirely (successful login clears the username
// counter, including earlier failures in the window).
func (l *attemptLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

// pruneLocked drops expired entries once the map grows large, so
// spraying random usernames/IPs cannot grow it without bound.
// Entries inside their window are kept (they are the ones that
// matter); the map is then bounded by distinct keys per window.
func (l *attemptLimiter) pruneLocked(now time.Time) {
	if len(l.entries) < 4096 {
		return
	}
	for k, e := range l.entries {
		if !now.Before(e.windowStart.Add(l.window)) {
			delete(l.entries, k)
		}
	}
}

// loginUserKey keys the per-username counter. The username is
// lowercased to match the case-insensitive lookup (UNIQUE COLLATE
// NOCASE) so case variants share one counter, and hashed so the
// map never stores raw usernames and key size is bounded regardless
// of input length.
func loginUserKey(username string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(username)))
	return "login:user:" + hex.EncodeToString(sum[:])
}

func loginIPKey(ip string) string { return "login:ip:" + ip }

func setupIPKey(ip string) string { return "setup:ip:" + ip }

const setupGlobalKey = "setup:global"
