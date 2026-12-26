package main

import (
	"database/sql"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRateLimiter(t *testing.T) {
	l := newRateLimiter(2, 50*time.Millisecond)
	if !l.allow("a") || !l.allow("a") || l.allow("a") {
		t.Fatal("burst of 2 not enforced")
	}
	if !l.allow("b") {
		t.Fatal("keys must be independent")
	}
	time.Sleep(60 * time.Millisecond)
	if !l.allow("a") {
		t.Fatal("bucket did not refill")
	}
}

func TestClientKey(t *testing.T) {
	cases := []struct{ remote, forwarded, want string }{
		{"198.51.100.7:1000", "", "198.51.100.7"},
		{"198.51.100.7:1000", "203.0.113.1", "198.51.100.7"}, // direct client cannot spoof
		{"172.17.0.1:1000", "1.1.1.1, 203.0.113.1", "203.0.113.1"},
		{"127.0.0.1:1000", "garbage", "127.0.0.1"},
		{"[2001:db8:1:2:3::4]:1000", "", "2001:db8:1:2::/64"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got := clientKey(r); got != c.want {
			t.Errorf("clientKey(%s, %q) = %s, want %s", c.remote, c.forwarded, got, c.want)
		}
	}
}

func TestLoginLimits(t *testing.T) {
	a, _ := domainApp(t)
	adminToken(t, a)
	from := func(ip, path, body string) int {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.RemoteAddr = ip + ":1000"
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, r)
		return w.Code
	}
	for range 10 {
		if code := from("198.51.100.7", "/api/v1/admin/login", `{"password":"bad"}`); code != http.StatusUnauthorized {
			t.Fatalf("code = %d", code)
		}
	}
	if code := from("198.51.100.7", "/api/v1/admin/login", `{"password":"test-password"}`); code != http.StatusTooManyRequests {
		t.Fatalf("guessing was not limited: %d", code)
	}
	if code := from("198.51.100.7", "/api/v1/mailboxes/restore", `{"address":"a@example.com","password":"bad"}`); code != http.StatusTooManyRequests {
		t.Fatalf("restore was not limited: %d", code)
	}
	if code := from("198.51.100.8", "/api/v1/admin/login", `{"password":"test-password"}`); code != http.StatusOK {
		t.Fatalf("another client was blocked: %d", code)
	}
}

func TestMailboxLimits(t *testing.T) {
	a, _ := domainApp(t)
	for range 20 {
		call(t, a, "POST", "/api/v1/mailboxes", "", `{}`, http.StatusCreated)
	}
	call(t, a, "POST", "/api/v1/mailboxes", "", `{}`, http.StatusTooManyRequests)
	a.createLimit = newRateLimiter(100, time.Minute)
	a.cfg.maxMailboxes = 20
	call(t, a, "POST", "/api/v1/mailboxes", "", `{}`, http.StatusServiceUnavailable)
}

func TestPreserveAndRestore(t *testing.T) {
	a, _ := domainApp(t)
	box := call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"keep"}`, http.StatusCreated)["token"].(string)
	call(t, a, "POST", "/api/v1/mailboxes/preserve", box, `{"password":"`+strings.Repeat("a", 73)+`"}`, http.StatusBadRequest)
	call(t, a, "POST", "/api/v1/mailboxes/preserve", box, `{"password":"`+strings.Repeat("a", 72)+`"}`, http.StatusOK)
	call(t, a, "POST", "/api/v1/mailboxes/restore", "", `{"address":"keep@example.com","password":"wrong-one"}`, http.StatusUnauthorized)
	call(t, a, "POST", "/api/v1/mailboxes/restore", "", `{"address":"keep@example.com","password":"`+strings.Repeat("a", 72)+`"}`, http.StatusOK)
	// Lifetime mailboxes have no password and must never be restorable.
	call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"nopass","retention":"lifetime"}`, http.StatusCreated)
	call(t, a, "POST", "/api/v1/mailboxes/restore", "", `{"address":"nopass@example.com","password":""}`, http.StatusUnauthorized)
}

func TestStorageLimit(t *testing.T) {
	a, _ := domainApp(t)
	box := call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"full"}`, http.StatusCreated)
	token := box["token"].(string)
	a.cfg.maxMailboxSize = 5000
	raw := []byte("From: a@b.com\r\nSubject: x\r\n\r\n" + strings.Repeat("a", 2500))
	if err := a.storeMessage("full@example.com", "a@b.com", raw); err != nil {
		t.Fatal(err)
	}
	if err := a.storeMessage("full@example.com", "a@b.com", raw); err == nil {
		t.Fatal("mailbox limit not enforced")
	}
	a.cfg.maxMailboxSize, a.cfg.maxStorage = 1<<20, 5000
	if err := a.storeMessage("full@example.com", "a@b.com", raw); err == nil {
		t.Fatal("total limit not enforced")
	}
	var id string
	if err := a.db.QueryRow(`SELECT id FROM messages`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	call(t, a, "DELETE", "/api/v1/messages/"+id, token, "", http.StatusOK)
	if err := a.storeMessage("full@example.com", "a@b.com", raw); err != nil {
		t.Fatalf("deleting did not free space: %v", err)
	}
}

func TestSizeMigration(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := newApp(db, config{})
	if err := a.initDB(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE messages DROP COLUMN size`,
		`INSERT INTO mailboxes(id,address,created_at) VALUES('b','x@example.com','2026-01-01')`,
		`INSERT INTO messages(id,mailbox_id,sender_address,body_text,received_at) VALUES('m','b','s','한글','2026-01-01')`,
		`INSERT INTO attachments(id,message_id,filename,size,path) VALUES('a','m','f',100,'p')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // the second start must be a no-op
		if err := a.initDB(); err != nil {
			t.Fatal(err)
		}
	}
	var size int
	if err := db.QueryRow(`SELECT size FROM messages`).Scan(&size); err != nil || size != messageOverhead+6+100 {
		t.Fatalf("size = %d, %v", size, err)
	}
}

func TestConnLimiter(t *testing.T) {
	l := newConnLimiter(nil)
	for range maxSMTPConnsPerIP {
		if !l.acquire("198.51.100.7") {
			t.Fatal("rejected below the cap")
		}
	}
	if l.acquire("198.51.100.7") || !l.acquire("198.51.100.8") {
		t.Fatal("per-client cap wrong")
	}
	for l.acquire("") {
	}
	if l.total != maxSMTPConns {
		t.Fatalf("total = %d", l.total)
	}
	server, client := net.Pipe()
	defer client.Close()
	conn := &limitedConn{Conn: server, release: func() { l.release("198.51.100.7") }}
	_ = conn.Close()
	_ = conn.Close() // go-smtp may close twice
	if l.total != maxSMTPConns-1 || !l.acquire("198.51.100.7") {
		t.Fatal("slot not released exactly once")
	}
}

func TestTokenInURL(t *testing.T) {
	a, _ := domainApp(t)
	token := call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"live"}`, http.StatusCreated)["token"].(string)
	call(t, a, "GET", "/api/v1/mailboxes/live@example.com/messages?token="+token, "", "", http.StatusUnauthorized)

	server := httptest.NewServer(a.routes())
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live@example.com?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(100 * time.Millisecond) // the handler registers after the upgrade
	if err := a.storeMessage("live@example.com", "a@b.com", []byte("Subject: hi\r\n\r\nbody")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var event map[string]any
	if err := conn.ReadJSON(&event); err != nil || event["type"] != "new_message" {
		t.Fatalf("event = %v, %v", event, err)
	}
}
