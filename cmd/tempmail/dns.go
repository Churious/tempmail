package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var errInvalidDomain = errors.New("invalid domain")

// normalizeDomain accepts what people actually paste (URLs, e-mail addresses,
// trailing dots, internationalized names) and returns a lowercase ASCII domain.
func normalizeDomain(input string) (string, error) {
	v := strings.TrimSpace(input)
	if _, rest, ok := strings.Cut(v, "://"); ok {
		v = rest
	}
	if i := strings.IndexAny(v, "/?#"); i >= 0 {
		v = v[:i]
	}
	if i := strings.LastIndex(v, "@"); i >= 0 {
		v = v[i+1:]
	}
	if host, _, err := net.SplitHostPort(v); err == nil {
		v = host
	}
	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(v, "."))
	// "mail." is prepended for the MX host, so leave room within the 253 limit.
	if err != nil || len(ascii) > 248 || !strings.Contains(ascii, ".") {
		return "", errInvalidDomain
	}
	for _, label := range strings.Split(ascii, ".") {
		if label == "" || len(label) > 63 {
			return "", errInvalidDomain
		}
	}
	if _, err := netip.ParseAddr(ascii); err == nil {
		return "", errInvalidDomain
	}
	// Rejects bare public suffixes such as "com" or "co.kr".
	if _, err := publicsuffix.EffectiveTLDPlusOne(ascii); err != nil {
		return "", errInvalidDomain
	}
	return ascii, nil
}

func mailHost(domain string) string { return "mail." + domain }

// zoneAndLabel splits a name into the zone managed at the DNS provider and the
// host label that has to be typed there ("@" for the zone apex).
func zoneAndLabel(name string) (zone, label string) {
	zone, err := publicsuffix.EffectiveTLDPlusOne(name)
	if err != nil || zone == name {
		return name, "@"
	}
	return zone, strings.TrimSuffix(name, "."+zone)
}

type dnsClient interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	LookupNS(ctx context.Context, name string) ([]*net.NS, error)
}

// publicDNS asks public resolvers first so a stale negative answer in the
// host's resolver does not hide a freshly added record.
type publicDNS struct{ resolvers []*net.Resolver }

func newPublicDNS() publicDNS {
	var d publicDNS
	for _, server := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
		d.resolvers = append(d.resolvers, &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, server)
		}})
	}
	d.resolvers = append(d.resolvers, net.DefaultResolver)
	return d
}

// lookup returns no error when the name simply has no such record.
func lookup[T any](resolvers []*net.Resolver, ctx context.Context, query func(context.Context, *net.Resolver) ([]T, error)) ([]T, error) {
	var last error
	for _, resolver := range resolvers {
		attempt, cancel := context.WithTimeout(ctx, 4*time.Second)
		result, err := query(attempt, resolver)
		cancel()
		var dnsErr *net.DNSError
		if err == nil || len(result) > 0 {
			return result, nil
		}
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return nil, nil
		}
		last = err
	}
	return nil, last
}

func (d publicDNS) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	return lookup(d.resolvers, ctx, func(ctx context.Context, r *net.Resolver) ([]*net.MX, error) { return r.LookupMX(ctx, name+".") })
}
func (d publicDNS) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return lookup(d.resolvers, ctx, func(ctx context.Context, r *net.Resolver) ([]netip.Addr, error) {
		return r.LookupNetIP(ctx, network, host+".")
	})
}
func (d publicDNS) LookupNS(ctx context.Context, name string) ([]*net.NS, error) {
	return lookup(d.resolvers, ctx, func(ctx context.Context, r *net.Resolver) ([]*net.NS, error) { return r.LookupNS(ctx, name+".") })
}

var dnsProviders = []struct{ match, id string }{
	{".ns.cloudflare.com", "cloudflare"},
	{".awsdns-", "route53"},
	{".gabia.", "gabia"},
	{".cafe24.", "cafe24"},
	{".domaincontrol.com", "godaddy"},
	{".registrar-servers.com", "namecheap"},
}

func detectProvider(ctx context.Context, dns dnsClient, zone string) string {
	servers, err := dns.LookupNS(ctx, zone)
	if err != nil {
		return ""
	}
	for _, server := range servers {
		host := strings.ToLower(server.Host)
		for _, provider := range dnsProviders {
			if strings.Contains(host, provider.match) {
				return provider.id
			}
		}
	}
	return ""
}

func cleanMX(records []*net.MX) []*net.MX {
	out := make([]*net.MX, 0, len(records))
	for _, mx := range records {
		// "MX 0 ." (RFC 7505) means the domain accepts no mail.
		if host := strings.ToLower(strings.TrimSuffix(mx.Host, ".")); host != "" {
			out = append(out, &net.MX{Host: host, Pref: mx.Pref})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Pref < out[j].Pref })
	return out
}

type checkResult struct {
	// Status is ok, missing, wrong, conflict or error.
	Status string   `json:"status"`
	Found  []string `json:"found"`
}

func checkAddress(ctx context.Context, dns dnsClient, host string, want netip.Addr) checkResult {
	addrs, err := dns.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return checkResult{"error", []string{}}
	}
	result := checkResult{"missing", []string{}}
	for _, addr := range addrs {
		addr = addr.Unmap()
		result.Found = append(result.Found, addr.String())
		if result.Status != "ok" {
			result.Status = "wrong"
		}
		if addr == want {
			result.Status = "ok"
		}
	}
	return result
}

// checkMX requires the most preferred MX to lead here. Another server at the
// same or a better preference would receive some or all of the mail.
func checkMX(ctx context.Context, dns dnsClient, domain string, want netip.Addr) checkResult {
	records, err := dns.LookupMX(ctx, domain)
	if err != nil {
		return checkResult{"error", []string{}}
	}
	records = cleanMX(records)
	result := checkResult{"missing", []string{}}
	if len(records) == 0 {
		return result
	}
	ours, others := false, false
	for _, mx := range records {
		result.Found = append(result.Found, mx.Host)
		if mx.Host == mailHost(domain) || checkAddress(ctx, dns, mx.Host, want).Status == "ok" {
			ours = true
		} else {
			others = true
		}
	}
	switch {
	case ours && others:
		result.Status = "conflict"
	case ours:
		result.Status = "ok"
	default:
		result.Status = "wrong"
	}
	return result
}

// probeSMTP connects to our own public address. Failure is inconclusive: many
// routers do not support reaching the public address from inside (hairpin NAT).
func probeSMTP(ctx context.Context, address, banner string) bool {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(conn, 512)).ReadString('\n')
	return err == nil && strings.HasPrefix(line, "220 "+banner)
}

func parsePublicIP(v string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(v))
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || cgnat.Contains(addr) {
		return netip.Addr{}, false
	}
	return addr, true
}

func fetchPublicIP(ctx context.Context) (netip.Addr, bool) {
	client := &http.Client{Timeout: 4 * time.Second}
	for _, url := range []string{"https://checkip.amazonaws.com", "https://api.ipify.org"} {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			continue
		}
		response, err := client.Do(request)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, 64))
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			continue
		}
		if addr, ok := parsePublicIP(string(body)); ok {
			return addr, true
		}
	}
	return netip.Addr{}, false
}

// proxiedByCloudflare spots records left on Cloudflare's HTTP proxy.
func proxiedByCloudflare(found []string) bool {
	for _, value := range found {
		addr, err := netip.ParseAddr(value)
		if err != nil {
			continue
		}
		for _, cidr := range []string{"104.16.0.0/12", "172.64.0.0/13", "188.114.96.0/20"} {
			if netip.MustParsePrefix(cidr).Contains(addr) {
				return true
			}
		}
	}
	return false
}
