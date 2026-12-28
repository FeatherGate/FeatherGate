package app

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

func randomToken(prefix string, bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func HashPassword(password string) (string, error) {
	if len(password) < 12 {
		return "", errors.New("password must be at least 12 characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	const memory uint32 = 64 * 1024
	const iterations uint32 = 3
	const parallelism uint8 = 2
	hash := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, iterations, parallelism, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash)), nil
}

func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var memory, iterations uint64
	var parallelism uint64
	params := strings.Split(parts[3], ",")
	if len(params) != 3 {
		return false
	}
	for _, p := range params {
		kv := strings.SplitN(p, "=", 2)
		if len(kv) != 2 {
			return false
		}
		v, err := strconv.ParseUint(kv[1], 10, 32)
		if err != nil {
			return false
		}
		switch kv[0] {
		case "m":
			memory = v
		case "t":
			iterations = v
		case "p":
			parallelism = v
		default:
			return false
		}
	}
	if memory < 8*1024 || memory > 1024*1024 || iterations < 1 || iterations > 20 || parallelism < 1 || parallelism > 16 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) < 16 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, uint32(iterations), uint32(memory), uint8(parallelism), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

const (
	loginFailureLimit  = 5
	loginFailureWindow = time.Minute
	loginLockDuration  = 5 * time.Minute
	// loginMaxEntries caps limiter memory: callers key by client address only, so
	// a flood of distinct addresses still cannot grow the table without bound.
	loginMaxEntries = 4096
)

type loginAttempt struct {
	failures    []time.Time
	lockedUntil time.Time
}

func (e *loginAttempt) lastFailure() time.Time {
	if n := len(e.failures); n > 0 {
		return e.failures[n-1]
	}
	return time.Time{}
}

// idle reports whether the entry no longer carries throttling state: it is not
// locked and has no failure inside the counting window.
func (e *loginAttempt) idle(now time.Time) bool {
	return now.After(e.lockedUntil) && !e.lastFailure().After(now.Add(-loginFailureWindow))
}

type LoginLimiter struct {
	mu        sync.Mutex
	entries   map[string]*loginAttempt
	now       func() time.Time
	nextSweep time.Time
}

func NewLoginLimiter() *LoginLimiter {
	return &LoginLimiter{entries: map[string]*loginAttempt{}, now: time.Now}
}
func (l *LoginLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expire(now)
	e := l.entries[key]
	return e == nil || now.After(e.lockedUntil)
}
func (l *LoginLimiter) Failure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expire(now)
	e := l.entries[key]
	if e == nil {
		l.makeRoom(now)
		e = &loginAttempt{}
		l.entries[key] = e
	}
	cut := now.Add(-loginFailureWindow)
	var keep []time.Time
	for _, t := range e.failures {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	e.failures = append(keep, now)
	// Only the newest loginFailureLimit failures can decide a lockout.
	if len(e.failures) > loginFailureLimit {
		e.failures = e.failures[len(e.failures)-loginFailureLimit:]
	}
	if len(e.failures) >= loginFailureLimit {
		e.lockedUntil = now.Add(loginLockDuration)
	}
}
func (l *LoginLimiter) Success(key string) { l.mu.Lock(); delete(l.entries, key); l.mu.Unlock() }

// expire drops idle entries. The scan runs at most once per failure window so
// the common path stays constant-time.
func (l *LoginLimiter) expire(now time.Time) {
	if now.Before(l.nextSweep) {
		return
	}
	l.nextSweep = now.Add(loginFailureWindow)
	l.sweep(now)
}

func (l *LoginLimiter) sweep(now time.Time) {
	for key, e := range l.entries {
		if e.idle(now) {
			delete(l.entries, key)
		}
	}
}

// makeRoom keeps the table below loginMaxEntries before a new key is added:
// idle entries go first, then the entry whose last failure is oldest.
func (l *LoginLimiter) makeRoom(now time.Time) {
	if len(l.entries) < loginMaxEntries {
		return
	}
	l.sweep(now)
	if len(l.entries) < loginMaxEntries {
		return
	}
	var oldestKey string
	var oldest time.Time
	found := false
	for key, e := range l.entries {
		if last := e.lastFailure(); !found || last.Before(oldest) {
			oldestKey, oldest, found = key, last, true
		}
	}
	delete(l.entries, oldestKey)
}

func newRequestID() string {
	v, err := randomToken("req_", 18)
	if err != nil {
		return fmt.Sprintf("req_%d", time.Now().UnixNano())
	}
	return v
}
