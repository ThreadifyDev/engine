package job

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrEgressBlocked is returned (wrapped) when ctx.http(...) targets a host or
// address the job egress policy doesn't allow.
var ErrEgressBlocked = errors.New("job egress blocked")

// EgressPolicy limits where hosted jobs may connect. A nil policy means
// unrestricted (library and test use); the Engine always sets one.
//
//   - Public addresses are allowed unless AllowedHosts is non-empty, in which
//     case the URL host must match an entry.
//   - Loopback, private (RFC 1918 / ULA) and CGNAT addresses are allowed only
//     when the host explicitly matches an entry or AllowPrivateNetworks is set.
//   - Link-local addresses are allowed only when an IP/CIDR entry contains them.
//   - Cloud metadata endpoints, multicast and unspecified addresses are never allowed.
//
// Every resolved address is checked at dial time, so DNS rebinding and
// redirects can't reach a blocked address.
type EgressPolicy struct {
	// AllowedHosts entries: "billing.internal", "*.example.com", "10.0.0.0/8",
	// "192.168.1.20", or "*" (any public host).
	AllowedHosts         []string
	AllowPrivateNetworks bool
}

var (
	cgnatPrefix   = netip.MustParsePrefix("100.64.0.0/10")
	metadataAddrs = []netip.Addr{
		netip.MustParseAddr("169.254.169.254"), // AWS, GCP, Azure, OpenStack
		netip.MustParseAddr("169.254.170.2"),   // AWS ECS task metadata
		netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
		netip.MustParseAddr("fd00:ec2::254"),   // AWS IPv6
	}
	egressTransports sync.Map // policy key -> *http.Transport
)

func (p *EgressPolicy) key() string {
	entries := append([]string(nil), p.AllowedHosts...)
	sort.Strings(entries)
	return fmt.Sprintf("%t|%s", p.AllowPrivateNetworks, strings.Join(entries, ","))
}

func normalizeHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimSuffix(host, ".")
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
}

// checkHost reports whether host may be called at all and whether it is
// explicitly allowlisted (which also permits private addresses).
func (p *EgressPolicy) checkHost(host string) (explicit bool, err error) {
	host = normalizeHost(host)
	if host == "" {
		return false, fmt.Errorf("%w: url must include a host", ErrEgressBlocked)
	}
	if len(p.AllowedHosts) == 0 {
		return false, nil
	}
	hostIP, hostParseErr := netip.ParseAddr(host)
	hostIsIP := hostParseErr == nil
	matched := false
	for _, raw := range p.AllowedHosts {
		entry := normalizeHost(raw)
		if entry == "" {
			continue
		}
		if entry == "*" {
			matched = true
			continue
		}
		if matchExplicitHostEntry(entry, host, hostIP, hostIsIP) {
			return true, nil
		}
	}
	if matched {
		return false, nil
	}
	return false, fmt.Errorf("%w: host %q is not in the job HTTP allowlist (jobs.http.allowed_hosts)", ErrEgressBlocked, host)
}

func matchExplicitHostEntry(entry, host string, hostIP netip.Addr, hostIsIP bool) bool {
	switch {
	case strings.HasPrefix(entry, "*."):
		return strings.HasSuffix(host, entry[1:])
	case strings.Contains(entry, "/"):
		if !hostIsIP {
			return false
		}
		prefix, err := netip.ParsePrefix(entry)
		return err == nil && prefix.Contains(hostIP.Unmap())
	default:
		return entry == host
	}
}

func (p *EgressPolicy) cidrContains(ip netip.Addr) bool {
	for _, raw := range p.AllowedHosts {
		entry := normalizeHost(raw)
		if prefix, err := netip.ParsePrefix(entry); err == nil && prefix.Contains(ip) {
			return true
		}
		if addr, err := netip.ParseAddr(entry); err == nil && addr.Unmap() == ip {
			return true
		}
	}
	return false
}

// checkIP decides whether a resolved address may be dialed.
func (p *EgressPolicy) checkIP(host string, ip netip.Addr, explicit bool) error {
	ip = ip.Unmap()
	if isMetadataAddr(ip) {
		return fmt.Errorf("%w: %s resolves to a cloud metadata address", ErrEgressBlocked, host)
	}
	switch {
	case ip.IsUnspecified() || ip.IsMulticast():
		return fmt.Errorf("%w: %s resolves to %s", ErrEgressBlocked, host, ip)
	case ip.IsLinkLocalUnicast():
		if p.cidrContains(ip) {
			return nil
		}
		return fmt.Errorf("%w: %s resolves to link-local address %s; list it in jobs.http.allowed_hosts", ErrEgressBlocked, host, ip)
	case isPrivateNetworkAddr(ip):
		if explicit || p.AllowPrivateNetworks || p.cidrContains(ip) {
			return nil
		}
		return fmt.Errorf("%w: %s resolves to private address %s; list the host in jobs.http.allowed_hosts or set jobs.http.allow_private_networks", ErrEgressBlocked, host, ip)
	}
	return nil
}

func isMetadataAddr(ip netip.Addr) bool {
	for _, m := range metadataAddrs {
		if ip == m {
			return true
		}
	}
	return false
}

func isPrivateNetworkAddr(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || cgnatPrefix.Contains(ip)
}

func (p *EgressPolicy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	host = normalizeHost(host)
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// checkResolved resolves host and verifies every address; used when a custom
// transport (tests) means the guarded dialer isn't in play.
func (p *EgressPolicy) checkResolved(ctx context.Context, host string) error {
	explicit, err := p.checkHost(host)
	if err != nil {
		return err
	}
	ips, err := p.resolve(ctx, host)
	if err != nil {
		return err
	}
	for _, ip := range ips {
		if err := p.checkIP(host, ip, explicit); err != nil {
			return err
		}
	}
	return nil
}

func (p *EgressPolicy) dialContext(base *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		explicit, err := p.checkHost(host)
		if err != nil {
			return nil, err
		}
		ips, err := p.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, ip := range ips {
			if err := p.checkIP(host, ip, explicit); err != nil {
				lastErr = err
				continue
			}
			conn, err := base.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no addresses found for %s", host)
		}
		return nil, lastErr
	}
}

// Transport returns a shared transport whose dialer enforces the policy.
// Connector clients use the same DNS and metadata protections as hosted jobs.
func (p *EgressPolicy) Transport() *http.Transport {
	key := p.key()
	if t, ok := egressTransports.Load(key); ok {
		return t.(*http.Transport)
	}
	t := defaultHTTPTransport.Clone()
	t.Proxy = nil // dial targets directly so every address is checked
	t.DialContext = p.dialContext(&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second})
	actual, _ := egressTransports.LoadOrStore(key, t)
	return actual.(*http.Transport)
}
