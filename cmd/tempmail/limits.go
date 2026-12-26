package main

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	maxSMTPConns      = 40
	maxSMTPConnsPerIP = 10
	maxSocketsPerBox  = 10
	messageOverhead   = 1024 // counted per message so tiny mails still use quota
	maxPasswordBytes  = 72   // bcrypt limit
)

// rateLimiter is a token bucket per key: burst requests at once, then one more
// every refill interval.
type rateLimiter struct {
	mu      sync.Mutex
	burst   float64
	refill  time.Duration
	buckets map[string]bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newRateLimiter(burst int, refill time.Duration) *rateLimiter {
	return &rateLimiter{burst: float64(burst), refill: refill, buckets: make(map[string]bucket)}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.buckets) > 10000 {
		full := time.Duration(l.burst) * l.refill
		for k, b := range l.buckets {
			if now.Sub(b.at) > full {
				delete(l.buckets, k)
			}
		}
	}
	b, ok := l.buckets[key]
	if !ok {
		b = bucket{tokens: l.burst, at: now}
	}
	b.tokens = min(l.burst, b.tokens+float64(now.Sub(b.at))/float64(l.refill))
	b.at = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	l.buckets[key] = b
	return allowed
}

func (l *rateLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, key)
}

// clientKey identifies the caller for rate limits. X-Forwarded-For is only
// believed when the connection comes from a private address, i.e. a reverse
// proxy next to us; its last entry is the one that proxy added.
func clientKey(r *http.Request) string {
	addr, err := netip.ParseAddr(hostOnly(r.RemoteAddr))
	if err != nil {
		return r.RemoteAddr
	}
	addr = addr.Unmap()
	if addr.IsPrivate() || addr.IsLoopback() {
		forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
		last := strings.TrimSpace(forwarded[strings.LastIndex(forwarded, ",")+1:])
		if client, err := netip.ParseAddr(last); err == nil {
			addr = client.Unmap()
		}
	}
	return networkKey(addr)
}

// networkKey groups IPv6 by /64, since one host usually controls all of it.
func networkKey(addr netip.Addr) string {
	if addr.Is6() {
		if prefix, err := addr.WithZone("").Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

func (a *app) rateLimited(w http.ResponseWriter, limiter *rateLimiter, key string) bool {
	if limiter.allow(key) {
		return false
	}
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusTooManyRequests, "too many requests")
	return true
}

// A comparison against dummyHash keeps the response time the same when there
// is no such account.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte(newID()), bcrypt.DefaultCost)

// checkPassword bounds how many CPU-heavy comparisons run at once.
func (a *app) checkPassword(hash, password string) bool {
	a.bcryptSlots <- struct{}{}
	defer func() { <-a.bcryptSlots }()
	if hash == "" {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (a *app) hashPassword(password string) (string, error) {
	a.bcryptSlots <- struct{}{}
	defer func() { <-a.bcryptSlots }()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

func validPassword(password string) bool {
	return len(password) >= 8 && len(password) <= maxPasswordBytes
}

// connLimiter closes connections beyond the total and per-client caps.
type connLimiter struct {
	net.Listener
	mu    sync.Mutex
	total int
	perIP map[string]int
}

func newConnLimiter(l net.Listener) *connLimiter {
	return &connLimiter{Listener: l, perIP: make(map[string]int)}
}

func (l *connLimiter) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		key := ""
		// Behind Docker NAT everyone can share one private address, so only
		// public addresses get a cap of their own.
		if addr, err := netip.ParseAddr(hostOnly(conn.RemoteAddr().String())); err == nil {
			if addr = addr.Unmap(); !addr.IsPrivate() && !addr.IsLoopback() {
				key = networkKey(addr)
			}
		}
		if l.acquire(key) {
			return &limitedConn{Conn: conn, release: func() { l.release(key) }}, nil
		}
		_ = conn.Close()
	}
}

func (l *connLimiter) acquire(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= maxSMTPConns || (key != "" && l.perIP[key] >= maxSMTPConnsPerIP) {
		return false
	}
	l.total++
	if key != "" {
		l.perIP[key]++
	}
	return true
}

func (l *connLimiter) release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if key != "" {
		if l.perIP[key]--; l.perIP[key] <= 0 {
			delete(l.perIP, key)
		}
	}
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	c.once.Do(c.release)
	return c.Conn.Close()
}

// addMessageSize adds the quota column to databases created before it existed.
func (a *app) addMessageSize() error {
	var found int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name='size'`).Scan(&found); err != nil || found > 0 {
		return err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN size INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE messages SET size=?+COALESCE(length(CAST(body_text AS BLOB)),0)+COALESCE(length(CAST(body_html AS BLOB)),0)
 +COALESCE((SELECT SUM(size) FROM attachments WHERE message_id=messages.id),0)`, messageOverhead); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) hasRoom(mailboxID string, incoming int64) (bool, error) {
	var total, box int64
	err := a.db.QueryRow(`SELECT COALESCE(SUM(size),0),COALESCE(SUM(CASE WHEN mailbox_id=? THEN size END),0) FROM messages`, mailboxID).Scan(&total, &box)
	return total+incoming <= a.cfg.maxStorage && box+incoming <= a.cfg.maxMailboxSize, err
}

// dropStaleSessions forgets tokens whose mailbox no longer exists.
func (a *app) dropStaleSessions() {
	a.sessions.Range(func(token, value any) bool {
		var found int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM mailboxes WHERE id=?`, value.(session).MailboxID).Scan(&found); err == nil && found == 0 {
			a.sessions.Delete(token)
		}
		return true
	})
}
