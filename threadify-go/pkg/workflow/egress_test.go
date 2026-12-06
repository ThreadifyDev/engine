package workflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEgressPolicyHostAllowlist(t *testing.T) {
	open := &EgressPolicy{}
	explicit, err := open.checkHost("api.example.com")
	require.NoError(t, err)
	require.False(t, explicit)

	p := &EgressPolicy{AllowedHosts: []string{"billing.internal", "*.partner.example", "10.20.0.0/16"}}
	for _, host := range []string{"billing.internal", "BILLING.internal.", "api.partner.example", "10.20.3.4"} {
		explicit, err := p.checkHost(host)
		require.NoError(t, err, host)
		require.True(t, explicit, host)
	}
	_, err = p.checkHost("evil.example")
	require.ErrorIs(t, err, ErrEgressBlocked)
	_, err = p.checkHost("partner.example.evil")
	require.ErrorIs(t, err, ErrEgressBlocked)

	star := &EgressPolicy{AllowedHosts: []string{"*"}}
	explicit, err = star.checkHost("anything.example")
	require.NoError(t, err)
	require.False(t, explicit, "* allows public hosts but doesn't unlock private addresses")
}

func TestEgressPolicyAddressRules(t *testing.T) {
	p := &EgressPolicy{}
	ip := netip.MustParseAddr
	require.NoError(t, p.checkIP("h", ip("93.184.216.34"), false))
	for _, blocked := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "172.16.0.9", "100.64.1.1", "::1", "fc00::1", "169.254.1.1", "0.0.0.0", "224.0.0.1"} {
		require.ErrorIs(t, p.checkIP("h", ip(blocked), false), ErrEgressBlocked, blocked)
	}
	// Explicitly allowlisted hosts may resolve to private addresses...
	require.NoError(t, p.checkIP("billing.internal", ip("10.1.2.3"), true))
	// ...but link-local needs an IP/CIDR entry, and metadata is never allowed.
	require.ErrorIs(t, p.checkIP("h", ip("169.254.1.1"), true), ErrEgressBlocked)
	require.ErrorIs(t, p.checkIP("h", ip("169.254.169.254"), true), ErrEgressBlocked)
	require.ErrorIs(t, p.checkIP("h", ip("::ffff:169.254.169.254"), true), ErrEgressBlocked)

	priv := &EgressPolicy{AllowPrivateNetworks: true, AllowedHosts: []string{"169.254.10.0/24", "169.254.169.254"}}
	require.NoError(t, priv.checkIP("h", ip("192.168.1.1"), false))
	require.NoError(t, priv.checkIP("h", ip("169.254.10.5"), false))
	require.ErrorIs(t, priv.checkIP("h", ip("169.254.169.254"), false), ErrEgressBlocked)
}

func TestEgressPolicyEnforcedOnHTTPCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	call := func(cfg HTTPConfig, path string) httpExecResponse {
		req := httpExecRequest{Seq: 1, StepName: "s", URL: srv.URL + path}
		req.Options.Method = "GET"
		resp, _ := executeWorkflowHTTP(context.Background(), "run-1", cfg, false, false, nil, req)
		return resp
	}

	// Default policy: loopback blocked at dial time by the guarded transport.
	resp := call(HTTPConfig{Egress: &EgressPolicy{}}, "/")
	require.Contains(t, resp.Error, "private address")

	// Allowlisted: reachable through the guarded transport.
	allow := &EgressPolicy{AllowedHosts: []string{u.Hostname()}}
	resp = call(HTTPConfig{Egress: allow}, "/")
	require.Empty(t, resp.Error)
	require.True(t, resp.OK)

	// Redirects are re-checked: the metadata address is never reachable.
	resp = call(HTTPConfig{Egress: allow}, "/redirect")
	require.Contains(t, resp.Error, "not in the workflow HTTP allowlist")

	open := &EgressPolicy{AllowPrivateNetworks: true}
	resp = call(HTTPConfig{Egress: open}, "/redirect")
	require.Contains(t, resp.Error, "cloud metadata")

	// Custom transports (tests) still get an up-front address check.
	resp = call(HTTPConfig{Egress: &EgressPolicy{}, Transport: http.DefaultTransport.(*http.Transport)}, "/")
	require.Contains(t, resp.Error, "private address")

	// Nil policy keeps the library unrestricted.
	resp = call(HTTPConfig{}, "/")
	require.True(t, resp.OK)
}
