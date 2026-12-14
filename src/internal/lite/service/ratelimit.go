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
//     so failures before it don't carry over; a user at the cap
//     waits out at most the remainder of the window — though an
//     attacker who keeps failing can re-fill the next one.
//   - per client IP: 30 failed attempts / 15 minutes,
//     catching credential stuffing across many usernames from one
//     source. The limit is higher because a branch NAT / reverse
//     proxy collapses many legitimate users onto one IP. Successful
//     logins refund their reservation, so only failures accumulate.
//   - setup passcode: 5 attempts / 15 minutes, keyed
//     globally AND per IP. Setup is a one-time bootstrap, so a
//     global cap is safe (worst case the real first setup waits out
//     a window; a persistent guesser can re-fill the next) and it
//     holds even if IPs are spoofed/rotated.
//
// The limiter is in-memory: a process restart resets all counters.
// Acceptable for the single-binary deployment; the window is short
// enough that restart-resetting is not a practical guessing channel.
//
// Attempts are reserved (counted) BEFORE the credential check, under
// one lock, so a concurrent burst cannot slip past the cap while
// bcrypt compares are still in flight. Blocked attempts are not
// counted and do not extend the window. Settlement on success
// (clear/refund) is scoped to the reservation's window: if the
// window rolled while the check ran, it must not wipe or refund
// the new window's counter.
const (
	defaultLoginUserLimit = 10
	defaultLoginIPLimit   = 30
	defaultSetupLimit     = 5
	defaultLoginWindow    = 15 * time.Minute
	// Password change/reset caps (F-12), same 15-minute window:
	// self-change mirrors the login caps (it verifies the current
	// password); super-admin reset is rarer and counts every
	// attempt, so 10/window per actor and per IP is generous for
	// real recoveries and tight for abuse.
	defaultPasswordChangeUserLimit = defaultLoginUserLimit
	defaultPasswordChangeIPLimit   = defaultLoginIPLimit
	defaultPasswordResetLimit      = 10
	// Public signup caps (landing PR2, spec D-L6): account creation
	// is far rarer than login, so the window is an hour and the caps
	// are tight — 5 signups/hour from one IP (a branch NAT sharing
	// one IP still fits a small team onboarding), 60/hour globally
	// (bounds trial-tenant spam even under IP rotation; a launch
	// burst past that waits out at most the window remainder).
	defaultSignupIPLimit     = 5
	defaultSignupGlobalLimit = 60
	defaultSignupWindow      = time.Hour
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
	// window is this entry's epoch: a fresh id per created entry,
	// so a reservation can tell its own window from a later one
	// (rollover, or reset+recreate) even at the same clock instant.
	window uint64
}

// attemptReservation records, per key, the window epoch an attempt
// was reserved in. Settlement (refund/reset) applies only while the
// key's current entry is still that window.
type attemptReservation map[string]uint64

// attemptLimiter is a fixed-window, in-memory attempt counter.
type attemptLimiter struct {
	mu         sync.Mutex
	entries    map[string]*limitEntry
	window     time.Duration
	now        func() time.Time // seam for tests
	nextWindow uint64
	lastPrune  time.Time
	// maxEntries is the F-16 hard cap on distinct keys. Pruning
	// only removes expired entries, so spraying distinct
	// usernames/IPs inside one window grew the map without bound.
	// Past the cap, attempts needing a NEW key are refused
	// (RateLimitError) while existing keys keep counting — memory
	// stays bounded (~a few MB) and already-seen users/IPs are
	// never locked out by someone else's spray.
	maxEntries int
}

const defaultLimiterMaxEntries = 65536

func newAttemptLimiter(window time.Duration) *attemptLimiter {
	return &attemptLimiter{
		entries:    make(map[string]*limitEntry),
		window:     window,
		now:        time.Now,
		maxEntries: defaultLimiterMaxEntries,
	}
}

// reserve counts one attempt against every key atomically. If any
// key is already at its limit in the current window, nothing is
// counted and the returned error carries the longest wait. On
// success it returns the reservation to settle (refund/reset)
// against once the credential check resolves.
func (l *attemptLimiter) reserve(keys []limitKey) (attemptReservation, error) {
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
		return nil, &RateLimitError{RetryAfter: retryAfter}
	}
	// F-16 hard cap: refuse attempts that would create entries past
	// maxEntries. Expired entries are force-pruned first (the
	// once-a-minute throttle in pruneLocked must not turn the cap
	// into a lockout after a spray window rolls over).
	if l.maxEntries > 0 {
		newKeys := 0
		for _, k := range keys {
			if l.entries[k.key] == nil {
				newKeys++
			}
		}
		if len(l.entries)+newKeys > l.maxEntries {
			l.pruneExpiredLocked(now)
			newKeys = 0
			for _, k := range keys {
				if l.entries[k.key] == nil {
					newKeys++
				}
			}
			if len(l.entries)+newKeys > l.maxEntries {
				return nil, &RateLimitError{RetryAfter: l.window}
			}
		}
	}
	res := make(attemptReservation, len(keys))
	for _, k := range keys {
		e := l.entries[k.key]
		if e == nil || !now.Before(e.windowStart.Add(l.window)) {
			l.nextWindow++
			e = &limitEntry{windowStart: now, window: l.nextWindow}
			l.entries[k.key] = e
		}
		e.count++
		res[k.key] = e.window
	}
	return res, nil
}

// refund returns one previously reserved attempt (e.g. a successful
// login's IP reservation: only failures should accumulate there).
// No-op if the key has moved to a newer window since the reservation.
func (l *attemptLimiter) refund(res attemptReservation, key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entries[key]; e != nil && e.window == res[key] && e.count > 0 {
		e.count--
	}
}

// reset clears a key entirely (successful login clears the username
// counter, including earlier failures in the window). No-op if the
// key has moved to a newer window since the reservation.
func (l *attemptLimiter) reset(res attemptReservation, key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entries[key]; e != nil && e.window == res[key] {
		delete(l.entries, key)
	}
}

// pruneLocked drops expired entries once the map grows large, so
// spraying random usernames/IPs cannot grow it without bound.
// Entries inside their window are kept (they are the ones that
// matter); the map is then bounded by distinct keys per window.
// The O(n) scan under the mutex runs at most once a minute.
func (l *attemptLimiter) pruneLocked(now time.Time) {
	if len(l.entries) < 4096 || now.Sub(l.lastPrune) < time.Minute {
		return
	}
	l.lastPrune = now
	l.pruneExpiredLocked(now)
}

func (l *attemptLimiter) pruneExpiredLocked(now time.Time) {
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

func signupIPKey(ip string) string { return "signup:ip:" + ip }

const signupGlobalKey = "signup:global"

// Password change/reset keys (F-12). Self-change guesses the CURRENT
// password, so it is capped like login (per user + per IP, failures
// accumulate); a super-admin reset needs no credential guess, so its
// cap bounds abuse of a hijacked super-admin session (per actor +
// per IP, every attempt counts).
func passwordChangeUserKey(userID int64) string {
	return fmt.Sprintf("pwchange:user:%d", userID)
}

func passwordChangeIPKey(ip string) string { return "pwchange:ip:" + ip }

func passwordResetActorKey(actorID int64) string {
	return fmt.Sprintf("pwreset:actor:%d", actorID)
}

func passwordResetIPKey(ip string) string { return "pwreset:ip:" + ip }
