package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

type fakeDNS struct {
	mx  map[string][]*net.MX
	ip  map[string][]netip.Addr
	ns  map[string][]*net.NS
	err error
}

func (f *fakeDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	return f.mx[name], f.err
}
func (f *fakeDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	return f.ip[host], f.err
}
func (f *fakeDNS) LookupNS(_ context.Context, name string) ([]*net.NS, error) {
	return f.ns[name], f.err
}

func domainApp(t *testing.T) (*app, *fakeDNS) {
	t.Helper()
	a := testApp(t)
	dns := &fakeDNS{mx: map[string][]*net.MX{}, ip: map[string][]netip.Addr{}, ns: map[string][]*net.NS{}}
	a.dns = dns
	a.detectIP = func(context.Context) (netip.Addr, bool) { return netip.MustParseAddr("203.0.113.10"), true }
	a.probeSMTP = func(context.Context, string, string) bool { return true }
	return a, dns
}

func call(t *testing.T, a *app, method, path, token, body string, want int) map[string]any {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	a.routes().ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, want, response.Body.String())
	}
	var result map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &result)
	return result
}

func adminToken(t *testing.T, a *app) string {
	t.Helper()
	return call(t, a, "POST", "/api/v1/admin/setup", "", `{"password":"test-password"}`, http.StatusCreated)["token"].(string)
}

func TestNormalizeDomain(t *testing.T) {
	valid := map[string]string{
		"Example.COM": "example.com", " https://tmp.example.co.kr/path?q=1 ": "tmp.example.co.kr", "me@example.com": "example.com",
		"example.com.": "example.com", "http://example.com:8080": "example.com", "한글.com": "xn--bj0bj06e.com",
	}
	for input, want := range valid {
		if got, err := normalizeDomain(input); err != nil || got != want {
			t.Errorf("normalizeDomain(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"", "localhost", "com", "co.kr", "203.0.113.10", "a..com", "exa mple.com", "<b>.com", "a_b.com"} {
		if got, err := normalizeDomain(input); err == nil {
			t.Errorf("normalizeDomain(%q) accepted as %q", input, got)
		}
	}
}

func TestAdminAccess(t *testing.T) {
	a, _ := domainApp(t)
	for _, route := range []string{"GET /api/v1/admin/domains", "POST /api/v1/admin/domains", "DELETE /api/v1/admin/domains/example.com", "PUT /api/v1/admin/public-ip"} {
		method, path, _ := strings.Cut(route, " ")
		call(t, a, method, path, "", `{}`, http.StatusUnauthorized)
	}
	call(t, a, "POST", "/api/v1/admin/setup", "", `{"password":"short"}`, http.StatusBadRequest)
	token := adminToken(t, a)
	call(t, a, "POST", "/api/v1/admin/setup", "", `{"password":"another-password"}`, http.StatusConflict)
	call(t, a, "POST", "/api/v1/admin/login", "", `{"password":"another-password"}`, http.StatusUnauthorized)
	call(t, a, "POST", "/api/v1/admin/login", "", `{"password":"test-password"}`, http.StatusOK)
	call(t, a, "GET", "/api/v1/admin/domains", token, "", http.StatusOK)

	// A mailbox token must not grant admin access.
	mailbox := call(t, a, "POST", "/api/v1/mailboxes", "", `{}`, http.StatusCreated)["token"].(string)
	call(t, a, "GET", "/api/v1/admin/domains", mailbox, "", http.StatusUnauthorized)

	// ADMIN_PASSWORD takes over and closes first-run setup.
	a.cfg.adminPassword = "from-env"
	call(t, a, "POST", "/api/v1/admin/login", "", `{"password":"test-password"}`, http.StatusUnauthorized)
	call(t, a, "POST", "/api/v1/admin/login", "", `{"password":"from-env"}`, http.StatusOK)
}

func TestMultipleDomains(t *testing.T) {
	a, _ := domainApp(t)
	token := adminToken(t, a)
	call(t, a, "POST", "/api/v1/admin/domains", token, `{"domain":"nope"}`, http.StatusBadRequest)
	call(t, a, "POST", "/api/v1/admin/domains", token, `{"domain":"https://Second.net/"}`, http.StatusCreated)
	call(t, a, "POST", "/api/v1/admin/domains", token, `{"domain":"second.net"}`, http.StatusConflict)

	call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"demo","domain":"other.org"}`, http.StatusBadRequest)
	if got := call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"demo","domain":"second.net"}`, http.StatusCreated)["address"]; got != "demo@second.net" {
		t.Fatalf("address = %v", got)
	}
	if got := call(t, a, "POST", "/api/v1/mailboxes", "", `{"local_part":"demo"}`, http.StatusCreated)["address"]; got != "demo@example.com" {
		t.Fatalf("default address = %v", got)
	}

	s := &smtpSession{app: a}
	if err := s.Rcpt("demo@second.net", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Data(strings.NewReader("From: a@b.com\r\nSubject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	if info, err := a.loadDomain("second.net"); err != nil || info.FirstMailAt == nil {
		t.Fatalf("first mail was not recorded: %+v %v", info, err)
	}
	if info, _ := a.loadDomain("example.com"); info.FirstMailAt != nil {
		t.Fatal("first mail recorded on the wrong domain")
	}

	call(t, a, "DELETE", "/api/v1/admin/domains/example.com", token, "", http.StatusConflict) // pinned by DOMAIN
	call(t, a, "DELETE", "/api/v1/admin/domains/second.net", token, "", http.StatusOK)
	if err := (&smtpSession{app: a}).Rcpt("demo@second.net", nil); err == nil {
		t.Fatal("mail accepted for a removed domain")
	}
}

func TestNoDomainYet(t *testing.T) {
	a, _ := domainApp(t)
	if _, err := a.db.Exec(`DELETE FROM domains`); err != nil {
		t.Fatal(err)
	}
	call(t, a, "POST", "/api/v1/mailboxes", "", `{}`, http.StatusConflict)
}

func TestDomainGuide(t *testing.T) {
	a, dns := domainApp(t)
	token := adminToken(t, a)
	call(t, a, "POST", "/api/v1/admin/domains", token, `{"domain":"tmp.shop.co.kr"}`, http.StatusCreated)
	dns.ns["shop.co.kr"] = []*net.NS{{Host: "ada.ns.cloudflare.com."}}
	guide := call(t, a, "GET", "/api/v1/admin/domains/tmp.shop.co.kr", token, "", http.StatusOK)
	if guide["zone"] != "shop.co.kr" || guide["provider"] != "cloudflare" {
		t.Fatalf("guide = %v", guide)
	}
	records := guide["records"].([]any)
	address, mx := records[0].(map[string]any), records[1].(map[string]any)
	if address["label"] != "mail.tmp" || address["value"] != "203.0.113.10" || mx["label"] != "tmp" || mx["value"] != "mail.tmp.shop.co.kr" {
		t.Fatalf("records = %v", records)
	}

	existing := func(ip string) int {
		dns.mx["example.com"] = []*net.MX{{Host: "mail.example.com.", Pref: 10}}
		dns.ip["mail.example.com"] = []netip.Addr{netip.MustParseAddr(ip)}
		return len(call(t, a, "GET", "/api/v1/admin/domains/example.com", token, "", http.StatusOK)["existing_mx"].([]any))
	}
	if existing("198.51.100.7") != 1 {
		t.Fatal("another provider on mail.<domain> must be reported")
	}
	if existing("203.0.113.10") != 0 || existing("104.21.1.1") != 0 {
		t.Fatal("our own or proxied record must not be reported")
	}
}

func TestDomainCheck(t *testing.T) {
	ours, other := netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("198.51.100.7")
	cases := []struct {
		name       string
		mx         []*net.MX
		ip         map[string][]netip.Addr
		err        error
		address, m string
		ok         bool
	}{
		{name: "nothing registered", address: "missing", m: "missing"},
		{name: "correct", mx: []*net.MX{{Host: "mail.example.com.", Pref: 10}}, ip: map[string][]netip.Addr{"mail.example.com": {ours}}, address: "ok", m: "ok", ok: true},
		{name: "wrong ip", mx: []*net.MX{{Host: "mail.example.com.", Pref: 10}}, ip: map[string][]netip.Addr{"mail.example.com": {other}}, address: "wrong", m: "ok"},
		{name: "old mx only", mx: []*net.MX{{Host: "mx.other.net.", Pref: 1}}, ip: map[string][]netip.Addr{"mail.example.com": {ours}, "mx.other.net": {other}}, address: "ok", m: "wrong"},
		{name: "old mx remains", mx: []*net.MX{{Host: "mail.example.com.", Pref: 10}, {Host: "mx.other.net.", Pref: 1}}, ip: map[string][]netip.Addr{"mail.example.com": {ours}, "mx.other.net": {other}}, address: "ok", m: "conflict"},
		{name: "null mx", mx: []*net.MX{{Host: ".", Pref: 0}}, address: "missing", m: "missing"},
		{name: "resolver down", err: errors.New("timeout"), address: "error", m: "error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, dns := domainApp(t)
			token := adminToken(t, a)
			dns.mx["example.com"], dns.err = c.mx, c.err
			if c.ip != nil {
				dns.ip = c.ip
			}
			got := call(t, a, "POST", "/api/v1/admin/domains/example.com/check", token, "", http.StatusOK)
			address, mx := got["address"].(map[string]any)["status"], got["mx"].(map[string]any)["status"]
			if address != c.address || mx != c.m || got["dns_ok"] != c.ok {
				t.Fatalf("got address=%v mx=%v ok=%v", address, mx, got["dns_ok"])
			}
		})
	}
}

func TestPublicIP(t *testing.T) {
	a, _ := domainApp(t)
	token := adminToken(t, a)
	for _, bad := range []string{"192.168.0.2", "127.0.0.1", "100.64.1.1", "abc"} {
		call(t, a, "PUT", "/api/v1/admin/public-ip", token, `{"ip":"`+bad+`"}`, http.StatusBadRequest)
	}
	request := httptest.NewRequest("GET", "http://198.51.100.20:7200/", nil)
	if ip, _ := a.publicIP(context.Background(), request); ip.String() != "198.51.100.20" {
		t.Fatalf("host address not used: %v", ip)
	}
	call(t, a, "PUT", "/api/v1/admin/public-ip", token, `{"ip":"198.51.100.30"}`, http.StatusOK)
	if ip, _ := a.publicIP(context.Background(), request); ip.String() != "198.51.100.30" {
		t.Fatalf("saved address not used: %v", ip)
	}
}
