package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testPKI struct {
	caPEM         string
	serverCert    tls.Certificate
	clientCertPEM string
	clientKeyPEM  string
	caPool        *x509.CertPool
}

func makeTestPKI(t *testing.T) testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-gateway-ca"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	caCert, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))

	issue := func(cn string, eku x509.ExtKeyUsage, ips []net.IP) (string, string) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Minute),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{eku},
			IPAddresses:  ips,
			DNSNames:     []string{"localhost"},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		require.NoError(t, err)
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	}

	serverCertPEM, serverKeyPEM := issue("gateway-server", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	serverPair, err := tls.X509KeyPair([]byte(serverCertPEM), []byte(serverKeyPEM))
	require.NoError(t, err)
	clientCertPEM, clientKeyPEM := issue("gateway-client", x509.ExtKeyUsageClientAuth, nil)

	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM([]byte(caPEM)))
	return testPKI{
		caPEM:         caPEM,
		serverCert:    serverPair,
		clientCertPEM: clientCertPEM,
		clientKeyPEM:  clientKeyPEM,
		caPool:        pool,
	}
}

func startMTLSGatewayServer(t *testing.T, pki testPKI, expectedBearer, modelID string) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if expectedBearer != "" && r.Header.Get("Authorization") != "Bearer "+expectedBearer {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]string{{"id": modelID}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    pki.caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestAISettingsPersistenceMTLSAndReset(t *testing.T) {
	s, f := browserFixture(t)
	ctx := context.Background()
	owner, _ := userTestOwner(t, s)
	pki := makeTestPKI(t)

	cloudDefaults := AIGatewayDefaults{
		Enabled:        true,
		AgentMode:      "local",
		Auth:           "threadify_license",
		BaseURL:        "https://registry.usefused.com/api/ai/v1",
		Model:          "threadify-agent",
		LicenseKey:     "test-license-secret",
		InstallationID: "inst-1",
	}

	view, err := s.aiSettings(ctx, owner, cloudDefaults)
	require.NoError(t, err)
	require.Equal(t, "config", view.Source)
	require.Equal(t, "threadify_license", view.Auth)
	require.Equal(t, "https://registry.usefused.com/api/ai/v1", view.BaseURL)
	require.Equal(t, "threadify-agent", view.Model)
	require.True(t, view.ConfigDefault.Configured)
	require.True(t, view.CanManage)

	// Save a custom BYOM gateway with API key and mTLS PEMs.
	apiKey := "sk-byom-secret"
	eff, saved, err := s.saveAISettings(ctx, owner, cloudDefaults, AISettingsUpdate{
		BaseURL:       "https://gw.internal.test/v1/",
		Model:         "org/model",
		APIKey:        &apiKey,
		CACertPEM:     &pki.caPEM,
		ClientCertPEM: &pki.clientCertPEM,
		ClientKeyPEM:  &pki.clientKeyPEM,
	})
	require.NoError(t, err)
	require.Equal(t, "ui", saved.Source)
	require.Equal(t, "custom", saved.Auth) // defaults to custom
	require.Equal(t, "https://gw.internal.test/v1", saved.BaseURL)
	require.True(t, saved.HasAPIKey)
	require.True(t, saved.TLS.HasCACert)
	require.True(t, saved.TLS.MTLSConfigured)
	require.NotNil(t, saved.TLS.CACert)
	require.Contains(t, saved.TLS.CACert.Subject, "test-gateway-ca")
	require.NotNil(t, saved.TLS.ClientCert)
	require.Contains(t, saved.TLS.ClientCert.Subject, "gateway-client")
	require.Equal(t, apiKey, eff.APIKey)

	// Verify API view never leaks secrets.
	encoded, err := json.Marshal(saved)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), apiKey)
	require.NotContains(t, string(encoded), "PRIVATE KEY")
	require.NotContains(t, string(encoded), cloudDefaults.LicenseKey)

	// Persists across restart and keeps existing secrets when omitted in a partial update.
	restarted, err := NewBrowserService(ctx, s.pool, f)
	require.NoError(t, err)
	eff2, saved2, err := restarted.saveAISettings(ctx, owner, cloudDefaults, AISettingsUpdate{
		Model: "org/model-v2",
	})
	require.NoError(t, err)
	require.Equal(t, "org/model-v2", saved2.Model)
	require.Equal(t, apiKey, eff2.APIKey)
	require.Equal(t, strings.TrimSpace(pki.clientKeyPEM), eff2.ClientKeyPEM)
	require.True(t, saved2.TLS.MTLSConfigured)

	// Rejects HTTP URL when TLS/mTLS is configured, and mismatched/unpaired client certs.
	_, _, err = restarted.saveAISettings(ctx, owner, cloudDefaults, AISettingsUpdate{
		BaseURL: "http://127.0.0.1:11434/v1",
	})
	require.Error(t, err)

	empty := ""
	_, _, err = restarted.saveAISettings(ctx, owner, cloudDefaults, AISettingsUpdate{
		ClientKeyPEM: &empty,
	})
	require.Error(t, err)

	// Reset restores deployment/Cloud default.
	resetEff, resetView, err := restarted.resetAISettings(ctx, owner, cloudDefaults)
	require.NoError(t, err)
	require.Equal(t, "config", resetView.Source)
	require.Equal(t, "threadify_license", resetView.Auth)
	require.Equal(t, "https://registry.usefused.com/api/ai/v1", resetEff.BaseURL)
	require.False(t, resetView.TLS.MTLSConfigured)

	// Selecting auth=threadify_license without a base URL resolves Registry's /api/ai/v1 domain automatically.
	cloudEff, cloudSaved, err := restarted.saveAISettings(ctx, owner, AIGatewayDefaults{
		Enabled:     true,
		AgentMode:   "local",
		Auth:        "custom",
		RegistryURL: "https://registry.usefused.com",
		LicenseKey:  "test-license-secret",
	}, AISettingsUpdate{Auth: "threadify_license", ClearAPIKey: true})
	require.NoError(t, err)
	require.Equal(t, "threadify_license", cloudSaved.Auth)
	require.Equal(t, "https://registry.usefused.com/api/ai/v1", cloudEff.BaseURL)
	require.Equal(t, "threadify-agent", cloudEff.Model)
}

func TestAISettingsHTTPMTLSProbeAndAuth(t *testing.T) {
	s, _ := browserFixture(t)
	_, token := userTestOwner(t, s)
	pki := makeTestPKI(t)
	gw := startMTLSGatewayServer(t, pki, "mtls-secret-token", "org/local-model")

	defaults := AIGatewayDefaults{
		Enabled:   true,
		AgentMode: "local",
		Auth:      "custom",
	}
	var lastReload *EffectiveAIGateway
	handler := s.Wrap(s.AISettingsHandler(defaults, func(eff EffectiveAIGateway) {
		cp := eff
		lastReload = &cp
	}, http.NotFoundHandler()))

	call := func(method, path string, body any, withSession, withCSRF bool) *httptest.ResponseRecorder {
		var raw string
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			raw = string(b)
		}
		r := httptest.NewRequest(method, "http://127.0.0.1:8083"+path, strings.NewReader(raw))
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		if withSession {
			r.AddCookie(&http.Cookie{Name: s.cookieName(r, "session"), Value: token})
		}
		if withCSRF {
			csrf := s.signed("csrf", token)
			r.AddCookie(&http.Cookie{Name: s.cookieName(r, "csrf"), Value: csrf})
			r.Header.Set(BrowserCSRFHeader, csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	require.Equal(t, 404, call("GET", "/v1/engine/settings/ai", nil, false, false).Code)
	require.Equal(t, 404, call("GET", "/v1/engine/settings/ai", nil, true, false).Code)
	require.Equal(t, 401, call("PUT", "/v1/engine/settings/ai", map[string]any{}, false, false).Code)
	require.Equal(t, 403, call("POST", "/v1/engine/settings/ai/test", map[string]any{}, true, false).Code)

	// Probe over real mTLS without client cert fails with clear TLS error.
	w := call("POST", "/v1/engine/settings/ai/test", map[string]any{
		"base_url":    gw.URL + "/v1",
		"model":       "org/local-model",
		"ca_cert_pem": pki.caPEM,
	}, true, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var failRes AITestConnectionResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &failRes))
	require.False(t, failRes.OK)
	require.Contains(t, failRes.Code, "tls")

	// Probe with valid mTLS + bearer token succeeds and finds model.
	w = call("POST", "/v1/engine/settings/ai/test", map[string]any{
		"base_url":        gw.URL + "/v1",
		"model":           "org/local-model",
		"api_key":         "mtls-secret-token",
		"ca_cert_pem":     pki.caPEM,
		"client_cert_pem": pki.clientCertPEM,
		"client_key_pem":  pki.clientKeyPEM,
	}, true, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var okRes AITestConnectionResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &okRes))
	require.True(t, okRes.OK, okRes.Message)
	require.True(t, okRes.MTLS)
	require.NotNil(t, okRes.ModelFound)
	require.True(t, *okRes.ModelFound)

	// Save triggers onChange reload callback with full mTLS config.
	w = call("PUT", "/v1/engine/settings/ai", map[string]any{
		"base_url":        gw.URL + "/v1",
		"model":           "org/local-model",
		"api_key":         "mtls-secret-token",
		"ca_cert_pem":     pki.caPEM,
		"client_cert_pem": pki.clientCertPEM,
		"client_key_pem":  pki.clientKeyPEM,
	}, true, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NotNil(t, lastReload)
	require.Equal(t, "custom", lastReload.Auth)
	require.Equal(t, strings.TrimSpace(pki.clientKeyPEM), lastReload.ClientKeyPEM)

	// Empty body test probes the saved mTLS configuration.
	w = call("POST", "/v1/engine/settings/ai/test", map[string]any{}, true, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var savedProbe AITestConnectionResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &savedProbe))
	require.True(t, savedProbe.OK, savedProbe.Message)
	require.True(t, savedProbe.MTLS)
}

func TestAIGatewayValidationAndRealMTLSProbeUnit(t *testing.T) {
	pki := makeTestPKI(t)
	gw := startMTLSGatewayServer(t, pki, "unit-secret", "org/unit-model")

	// Cert summary & validation checks (no DB required).
	summary, err := parseCertSummary(pki.clientCertPEM)
	require.NoError(t, err)
	require.Contains(t, summary.Subject, "gateway-client")
	require.NotEmpty(t, summary.SHA256)

	svc := &BrowserService{}
	defaults := AIGatewayDefaults{Enabled: true, Auth: "custom"}

	// Defaults to custom auth and validates full mTLS keypair.
	key := "unit-secret"
	eff, err := svc.resolveCandidateGateway(nil, defaults, AISettingsUpdate{
		BaseURL:       gw.URL + "/v1/",
		Model:         "org/unit-model",
		APIKey:        &key,
		CACertPEM:     &pki.caPEM,
		ClientCertPEM: &pki.clientCertPEM,
		ClientKeyPEM:  &pki.clientKeyPEM,
	})
	require.NoError(t, err)
	require.Equal(t, "custom", eff.Auth)
	require.Equal(t, gw.URL+"/v1", eff.BaseURL)

	// Rejects HTTP URL with TLS certs.
	_, err = svc.resolveCandidateGateway(nil, defaults, AISettingsUpdate{
		BaseURL:   "http://127.0.0.1:11434/v1",
		Model:     "llama",
		CACertPEM: &pki.caPEM,
	})
	require.Error(t, err)

	// Rejects unpaired client cert without key.
	_, err = svc.resolveCandidateGateway(nil, defaults, AISettingsUpdate{
		BaseURL:       gw.URL + "/v1",
		Model:         "org/unit-model",
		ClientCertPEM: &pki.clientCertPEM,
	})
	require.Error(t, err)

	// Real mTLS transport succeeds against server requiring client cert.
	transport, mtlsUsed, err := buildGatewayTransport(eff)
	require.NoError(t, err)
	defer transport.CloseIdleConnections()
	require.True(t, mtlsUsed)

	req, err := http.NewRequest(http.MethodGet, eff.BaseURL+"/models", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+eff.APIKey)
	resp, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Missing client cert fails TLS handshake and classifies clearly.
	noClientEff := eff
	noClientEff.ClientCertPEM = ""
	noClientEff.ClientKeyPEM = ""
	noClientTransport, mtlsUsed2, err := buildGatewayTransport(noClientEff)
	require.NoError(t, err)
	defer noClientTransport.CloseIdleConnections()
	require.False(t, mtlsUsed2)
	_, err = (&http.Client{Transport: noClientTransport, Timeout: 5 * time.Second}).Get(eff.BaseURL + "/models")
	require.Error(t, err)
	code, _ := classifyGatewayError(err, false)
	require.Contains(t, code, "tls")
}

func TestAIGatewayHostedModelReload(t *testing.T) {
	defaults := AIGatewayDefaults{
		Enabled: true, Auth: "threadify_license", RegistryURL: "https://registry.example.test",
		BaseURL: "https://registry.example.test/api/ai/v1", Model: "threadify-agent",
		LicenseKey: "fixture-license", InstallationID: "fixture-installation",
	}
	service := &BrowserService{}
	selected, err := service.resolveCandidateGateway(nil, defaults, AISettingsUpdate{
		Auth: defaults.Auth, BaseURL: defaults.BaseURL, Model: "deepseek/deepseek-flash",
	})
	require.NoError(t, err)
	saved := &aiSettingsRow{Enabled: true, Auth: selected.Auth, BaseURL: selected.BaseURL, Model: selected.Model}
	reloaded, err := service.resolveGatewayForTest(saved, defaults, nil)
	require.NoError(t, err)
	require.Equal(t, "deepseek/deepseek-flash", reloaded.Model)
	header, err := resolveGatewayAuthHeader(reloaded)
	require.NoError(t, err)
	require.Equal(t, "Bearer fixture-license", header)
	require.Equal(t, "threadify-agent", buildAISettingsView(reloaded, defaults, true, nil).ConfigDefault.Model)

	custom, err := service.resolveCandidateGateway(saved, defaults, AISettingsUpdate{
		Auth: "custom", BaseURL: "https://custom.example.test/v1", Model: "local-model",
	})
	require.NoError(t, err)
	header, err = resolveGatewayAuthHeader(custom)
	require.NoError(t, err)
	require.Empty(t, header)
}

func TestAIGatewayCLIModelPropagationUnit(t *testing.T) {
	defaults := AIGatewayDefaults{
		Enabled:  true,
		Auth:     "custom",
		BaseURL:  "https://gw.internal.test/v1/",
		Model:    "org/web-model",
		CLIModel: "  org/cli-model  ",
	}

	eff := defaultGatewayFromConfig(defaults)
	require.Equal(t, "org/cli-model", eff.CLIModel)

	svc := &BrowserService{}
	candidate, err := svc.resolveCandidateGateway(nil, defaults, AISettingsUpdate{
		BaseURL: "https://gw.override.test/v1",
		Model:   "org/override-model",
	})
	require.NoError(t, err)
	require.Equal(t, "org/cli-model", candidate.CLIModel)
}

