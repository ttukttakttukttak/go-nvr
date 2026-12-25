package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	SessionCookieName = "gonvr_session"
	pbkdf2Iterations  = 210000
	pbkdf2KeyLen      = 32
	maxFailedAttempts = 5
	lockoutDuration   = 10 * time.Minute
)

type Manager struct {
	enabled      bool
	username     string
	iterations   int
	salt         []byte
	hash         []byte
	sessionTTL   time.Duration
	cookieSecure bool

	mu       sync.Mutex
	sessions map[string]sessionInfo
	failures map[string]*failInfo
}

type sessionInfo struct {
	username  string
	expiresAt time.Time
}

type failInfo struct {
	count       int
	lockedUntil time.Time
	lastSeen    time.Time
}

// HashPassword generates a salted PBKDF2-HMAC-SHA256 string safe to store in config.json.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

func NewManager(enabled bool, username, password string, sessionHours int, cookieSecure bool) (*Manager, error) {
	m := &Manager{
		enabled:      enabled,
		username:     username,
		sessionTTL:   time.Duration(sessionHours) * time.Hour,
		cookieSecure: cookieSecure,
		sessions:     make(map[string]sessionInfo),
		failures:     make(map[string]*failInfo),
	}
	if !enabled {
		return m, nil
	}
	if username == "" || password == "" {
		return nil, fmt.Errorf("auth is enabled but username or password is empty in config")
	}

	if strings.HasPrefix(password, "pbkdf2$") {
		iter, salt, hash, err := parsePBKDF2(password)
		if err != nil {
			return nil, fmt.Errorf("invalid pbkdf2 password hash: %w", err)
		}
		m.iterations = iter
		m.salt = salt
		m.hash = hash
	} else {
		// Derive salted PBKDF2 hash in memory so plaintext is never compared directly.
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		dk, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
		if err != nil {
			return nil, err
		}
		m.iterations = pbkdf2Iterations
		m.salt = salt
		m.hash = dk
	}

	go m.cleanupLoop()
	return m, nil
}

func parsePBKDF2(encoded string) (int, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return 0, nil, nil, fmt.Errorf("expected format pbkdf2$iter$salt$hash")
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 10000 {
		return 0, nil, nil, fmt.Errorf("invalid iteration count")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return 0, nil, nil, fmt.Errorf("invalid salt")
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(hash) < 16 {
		return 0, nil, nil, fmt.Errorf("invalid hash")
	}
	return iter, salt, hash, nil
}

func (m *Manager) Enabled() bool {
	return m.enabled
}

// Login validates credentials with IP brute-force protection and issues an HttpOnly session cookie.
func (m *Manager) Login(w http.ResponseWriter, r *http.Request, username, password string) (int, string) {
	if !m.enabled {
		return http.StatusOK, ""
	}

	ip := clientIP(r)
	if wait := m.checkLocked(ip); wait > 0 {
		return http.StatusTooManyRequests, fmt.Sprintf("로그인 시도 횟수 초과. %d초 후 다시 시도하세요.", int(wait.Seconds())+1)
	}

	userOK := subtle.ConstantTimeCompare([]byte(username), []byte(m.username)) == 1
	dk, err := pbkdf2.Key(sha256.New, password, m.salt, m.iterations, len(m.hash))
	passOK := err == nil && subtle.ConstantTimeCompare(dk, m.hash) == 1

	if !userOK || !passOK {
		rem := m.recordFailure(ip)
		if rem <= 0 {
			return http.StatusTooManyRequests, "로그인 실패 횟수 초과로 10분간 차단되었습니다."
		}
		return http.StatusUnauthorized, fmt.Sprintf("아이디 또는 비밀번호가 올바르지 않습니다. (남은 시도 %d회)", rem)
	}

	m.clearFailure(ip)

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return http.StatusInternalServerError, "세션 생성 오류"
	}
	token := hex.EncodeToString(tokenBytes)
	exp := time.Now().Add(m.sessionTTL)

	m.mu.Lock()
	m.sessions[token] = sessionInfo{username: m.username, expiresAt: exp}
	m.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(m.sessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   m.shouldSetSecure(r),
	})
	return http.StatusOK, ""
}

func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		m.mu.Lock()
		delete(m.sessions, c.Value)
		m.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   m.shouldSetSecure(r),
	})
}

func (m *Manager) AuthenticatedUser(r *http.Request) (string, bool) {
	if !m.enabled {
		return m.username, true
	}
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.sessions[c.Value]
	if !ok {
		return "", false
	}
	if time.Now().After(info.expiresAt) {
		delete(m.sessions, c.Value)
		return "", false
	}
	return info.username, true
}

func (m *Manager) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := m.AuthenticatedUser(r); !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error":"unauthorized"}`))
			return
		}
		next(w, r)
	}
}

func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (m *Manager) shouldSetSecure(r *http.Request) bool {
	if m.cookieSecure || r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (m *Manager) checkLocked(ip string) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	fi, ok := m.failures[ip]
	if !ok {
		return 0
	}
	if time.Now().Before(fi.lockedUntil) {
		return time.Until(fi.lockedUntil)
	}
	return 0
}

func (m *Manager) recordFailure(ip string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	fi, ok := m.failures[ip]
	if !ok || now.Sub(fi.lastSeen) > lockoutDuration {
		fi = &failInfo{}
		m.failures[ip] = fi
	}
	fi.count++
	fi.lastSeen = now
	if fi.count >= maxFailedAttempts {
		fi.lockedUntil = now.Add(lockoutDuration)
		fi.count = 0
		return 0
	}
	return maxFailedAttempts - fi.count
}

func (m *Manager) clearFailure(ip string) {
	m.mu.Lock()
	delete(m.failures, ip)
	m.mu.Unlock()
}

func (m *Manager) cleanupLoop() {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		m.mu.Lock()
		for k, s := range m.sessions {
			if now.After(s.expiresAt) {
				delete(m.sessions, k)
			}
		}
		for ip, fi := range m.failures {
			if now.After(fi.lockedUntil) && now.Sub(fi.lastSeen) > lockoutDuration {
				delete(m.failures, ip)
			}
		}
		m.mu.Unlock()
	}
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if ip := strings.TrimSpace(parts[0]); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
