package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const adminSessionTTL = 12 * time.Hour

func (a *app) initDomains() error {
	if _, err := a.db.Exec(`
CREATE TABLE IF NOT EXISTS domains (
 name TEXT PRIMARY KEY, created_at DATETIME NOT NULL, dns_ok INTEGER NOT NULL DEFAULT 0, first_mail_at DATETIME
);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`); err != nil {
		return err
	}
	for _, name := range a.envDomains() {
		if _, err := a.db.Exec(`INSERT OR IGNORE INTO domains(name,created_at) VALUES(?,?)`, name, time.Now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

// envDomains returns the domains pinned through DOMAIN (comma separated).
func (a *app) envDomains() []string {
	var out []string
	for _, raw := range strings.Split(a.cfg.domain, ",") {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if raw == "" {
			continue
		}
		name, err := normalizeDomain(raw)
		if err != nil {
			if raw != "localhost" {
				log.Printf("ignoring invalid DOMAIN entry %q", raw)
				continue
			}
			name = raw
		}
		out = append(out, name)
	}
	return out
}

func (a *app) isEnvDomain(name string) bool {
	for _, d := range a.envDomains() {
		if d == name {
			return true
		}
	}
	return false
}

func (a *app) domainNames() ([]string, error) {
	rows, err := a.db.Query(`SELECT name FROM domains ORDER BY created_at, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (a *app) domainExists(name string) bool {
	var one int
	return a.db.QueryRow(`SELECT 1 FROM domains WHERE name=?`, name).Scan(&one) == nil
}

func (a *app) setting(key string) string {
	var value string
	_ = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	return value
}

func (a *app) saveSetting(key, value string) error {
	_, err := a.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (a *app) adminConfigured() bool {
	return a.cfg.adminPassword != "" || a.setting("admin_password_hash") != ""
}

func (a *app) registerAdminRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/setup", a.handleSetupState)
	mux.HandleFunc("POST /api/v1/admin/setup", a.handleAdminSetup)
	mux.HandleFunc("POST /api/v1/admin/login", a.handleAdminLogin)
	mux.HandleFunc("PUT /api/v1/admin/public-ip", a.admin(a.handlePublicIP))
	mux.HandleFunc("GET /api/v1/admin/domains", a.admin(a.handleDomainList))
	mux.HandleFunc("POST /api/v1/admin/domains", a.admin(a.handleDomainAdd))
	mux.HandleFunc("GET /api/v1/admin/domains/{domain}", a.admin(a.handleDomainGuide))
	mux.HandleFunc("DELETE /api/v1/admin/domains/{domain}", a.admin(a.handleDomainDelete))
	mux.HandleFunc("POST /api/v1/admin/domains/{domain}/check", a.admin(a.handleDomainCheck))
}

func (a *app) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		expires, ok := a.adminSessions.Load(token)
		if !ok || time.Now().After(expires.(time.Time)) {
			a.adminSessions.Delete(token)
			writeError(w, http.StatusUnauthorized, "admin login required")
			return
		}
		next(w, r)
	}
}

func (a *app) issueAdminToken(w http.ResponseWriter, status int) {
	now := time.Now()
	a.adminSessions.Range(func(key, expires any) bool {
		if now.After(expires.(time.Time)) {
			a.adminSessions.Delete(key)
		}
		return true
	})
	token := newID()
	a.adminSessions.Store(token, now.Add(adminSessionTTL))
	writeJSON(w, status, map[string]any{"token": token})
}

func (a *app) handleSetupState(w http.ResponseWriter, _ *http.Request) {
	names, err := a.domainNames()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"admin_configured": a.adminConfigured(), "domains": names})
}

func (a *app) handleAdminSetup(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	// bcrypt only accepts up to 72 bytes.
	if len(input.Password) < 8 || len(input.Password) > 72 {
		writeError(w, http.StatusBadRequest, "password must be 8-72 bytes")
		return
	}
	if a.adminConfigured() {
		writeError(w, http.StatusConflict, "admin password is already set")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}
	// The insert decides the winner when two first-run requests race.
	result, err := a.db.Exec(`INSERT OR IGNORE INTO settings(key,value) VALUES('admin_password_hash',?)`, string(hash))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save password")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(w, http.StatusConflict, "admin password is already set")
		return
	}
	a.issueAdminToken(w, http.StatusCreated)
}

func (a *app) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	// One attempt at a time, with a pause after failures, slows down guessing.
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	var ok bool
	if a.cfg.adminPassword != "" {
		ok = subtle.ConstantTimeCompare([]byte(a.cfg.adminPassword), []byte(input.Password)) == 1
	} else {
		ok = bcrypt.CompareHashAndPassword([]byte(a.setting("admin_password_hash")), []byte(input.Password)) == nil
	}
	if !ok {
		time.Sleep(500 * time.Millisecond)
		writeError(w, http.StatusUnauthorized, "invalid password")
		return
	}
	a.issueAdminToken(w, http.StatusOK)
}

// publicIP prefers explicit configuration, then the address the admin is
// already using to reach this server, then an external lookup.
func (a *app) publicIP(ctx context.Context, r *http.Request) (netip.Addr, bool) {
	for _, value := range []string{a.setting("public_ip"), a.cfg.publicIP, hostOnly(r.Host)} {
		if addr, ok := parsePublicIP(value); ok {
			return addr, true
		}
	}
	a.ipMu.Lock()
	defer a.ipMu.Unlock()
	if a.detectedIP.IsValid() && time.Since(a.detectedAt) < 10*time.Minute {
		return a.detectedIP, true
	}
	addr, ok := a.detectIP(ctx)
	if ok {
		a.detectedIP, a.detectedAt = addr, time.Now()
	}
	return addr, ok
}

func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.Trim(hostport, "[]")
}

func (a *app) handlePublicIP(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IP string `json:"ip"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	value := ""
	if strings.TrimSpace(input.IP) != "" {
		addr, ok := parsePublicIP(input.IP)
		if !ok {
			writeError(w, http.StatusBadRequest, "ip must be a public IP address")
			return
		}
		value = addr.String()
	}
	if err := a.saveSetting("public_ip", value); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save IP")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"public_ip": value})
}

type domainInfo struct {
	Name        string     `json:"name"`
	DNSOK       bool       `json:"dns_ok"`
	FirstMailAt *time.Time `json:"first_mail_at"`
	Pinned      bool       `json:"pinned"`
}

func (a *app) loadDomain(name string) (domainInfo, error) {
	info := domainInfo{Name: name, Pinned: a.isEnvDomain(name)}
	var first sql.NullTime
	err := a.db.QueryRow(`SELECT dns_ok,first_mail_at FROM domains WHERE name=?`, name).Scan(&info.DNSOK, &first)
	if first.Valid {
		info.FirstMailAt = &first.Time
	}
	return info, err
}

// requestDomain loads the domain in the URL, or writes the error response.
func (a *app) requestDomain(w http.ResponseWriter, r *http.Request) (domainInfo, bool) {
	info, err := a.loadDomain(strings.ToLower(r.PathValue("domain")))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "domain not found")
		return info, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load domain")
		return info, false
	}
	return info, true
}

func (a *app) handleDomainList(w http.ResponseWriter, _ *http.Request) {
	names, err := a.domainNames()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	items := make([]domainInfo, 0, len(names))
	for _, name := range names {
		if info, err := a.loadDomain(name); err == nil {
			items = append(items, info)
		}
	}
	writeJSON(w, http.StatusOK, items)
}

func (a *app) handleDomainAdd(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Domain string `json:"domain"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	name, err := normalizeDomain(input.Domain)
	if err != nil {
		writeError(w, http.StatusBadRequest, "enter a domain such as example.com")
		return
	}
	result, err := a.db.Exec(`INSERT OR IGNORE INTO domains(name,created_at) VALUES(?,?)`, name, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save domain")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(w, http.StatusConflict, "domain already added")
		return
	}
	log.Printf("domain added name=%s", name)
	writeJSON(w, http.StatusCreated, domainInfo{Name: name})
}

func (a *app) handleDomainDelete(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requestDomain(w, r)
	if !ok {
		return
	}
	if info.Pinned {
		writeError(w, http.StatusConflict, "domain is set by the DOMAIN environment variable")
		return
	}
	if _, err := a.db.Exec(`DELETE FROM domains WHERE name=?`, info.Name); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to remove domain")
		return
	}
	log.Printf("domain removed name=%s", info.Name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type dnsRecord struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Label    string `json:"label"`
	Value    string `json:"value"`
	Priority *int   `json:"priority"`
}

func (a *app) handleDomainGuide(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requestDomain(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	ip, ipOK := a.publicIP(ctx, r)
	addressType, ipText := "A", ""
	if ipOK {
		ipText = ip.String()
		if ip.Is6() {
			addressType = "AAAA"
		}
	}
	host := mailHost(info.Name)
	zone, domainLabel := zoneAndLabel(info.Name)
	_, hostLabel := zoneAndLabel(host)
	priority := 10

	// Mail servers already in use here would stop receiving after the change.
	existing := make([]string, 0)
	if records, err := a.dns.LookupMX(ctx, info.Name); err == nil {
		for _, mx := range cleanMX(records) {
			if !ipOK {
				if mx.Host != host {
					existing = append(existing, mx.Host)
				}
				continue
			}
			result := checkAddress(ctx, a.dns, mx.Host, ip)
			// "mail.<domain>" may belong to another provider too. A missing or
			// proxied address there just means this setup is not finished.
			unfinished := mx.Host == host && (result.Status != "wrong" || proxiedByCloudflare(result.Found))
			if result.Status != "ok" && !unfinished {
				existing = append(existing, mx.Host)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"domain": info, "zone": zone, "public_ip": ipText, "provider": detectProvider(ctx, a.dns, zone), "existing_mx": existing,
		"records": []dnsRecord{
			{Type: addressType, Name: host, Label: hostLabel, Value: ipText},
			{Type: "MX", Name: info.Name, Label: domainLabel, Value: host, Priority: &priority},
		},
	})
}

func (a *app) handleDomainCheck(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requestDomain(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	ip, ipOK := a.publicIP(ctx, r)
	if !ipOK {
		writeError(w, http.StatusConflict, "public IP is unknown")
		return
	}
	address := checkAddress(ctx, a.dns, mailHost(info.Name), ip)
	mx := checkMX(ctx, a.dns, info.Name, ip)
	dnsOK := address.Status == "ok" && mx.Status == "ok"
	// A failed lookup says nothing about the records, so keep the last result.
	if address.Status != "error" && mx.Status != "error" {
		if _, err := a.db.Exec(`UPDATE domains SET dns_ok=? WHERE name=?`, dnsOK, info.Name); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save result")
			return
		}
	}
	smtpStatus := "unreachable"
	if message, _ := a.smtpError.Load().(string); message != "" {
		smtpStatus = "stopped"
	} else if a.probeSMTP(ctx, net.JoinHostPort(ip.String(), "25"), smtpBanner) {
		smtpStatus = "ok"
	}
	writeJSON(w, http.StatusOK, map[string]any{"address": address, "mx": mx, "smtp": smtpStatus, "dns_ok": dnsOK, "first_mail_at": info.FirstMailAt})
}
