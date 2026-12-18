package agentbundle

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
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Status struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// Manager owns one isolated agent process. Constructing it never installs or starts anything.
type Manager struct {
	options     Options
	mu          sync.RWMutex
	status      Status
	endpoint    string
	transport   *http.Transport
	cancel      context.CancelFunc
	done        chan struct{}
	startOnce   sync.Once
	diagnostics string
}

func New(options Options) (*Manager, error) {
	if options.EngineURL == "" {
		return nil, errors.New("local agent requires an Engine URL")
	}
	return &Manager{options: options, status: Status{State: "starting", Message: "Starting Threadify Agent"}, done: make(chan struct{})}, nil
}
func (m *Manager) DiagnosticsPath() string { m.mu.RLock(); defer m.mu.RUnlock(); return m.diagnostics }

func (m *Manager) Status() Status { m.mu.RLock(); defer m.mu.RUnlock(); return m.status }
func (m *Manager) Endpoint() (string, http.RoundTripper) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.status.State != "ready" {
		return "", nil
	}
	return m.endpoint, m.transport
}
func (m *Manager) set(state, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = Status{state, message}
	if state != "ready" {
		m.endpoint = ""
	}
}

// Start runs installation and startup in the background, independently of Engine readiness.
func (m *Manager) Start(parent context.Context) {
	m.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(parent)
		m.mu.Lock()
		m.cancel = cancel
		m.mu.Unlock()
		go func() { defer close(m.done); m.run(ctx) }()
	})
}
func (m *Manager) Close() error {
	m.mu.RLock()
	cancel := m.cancel
	m.mu.RUnlock()
	if cancel == nil {
		return nil
	}
	cancel()
	<-m.done
	return nil
}
type preparedRuntime struct {
	root      string
	entry     runtimeEntry
	work      string
	transport *http.Transport
}

func (p *preparedRuntime) cleanup() {
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	if p.work != "" {
		os.RemoveAll(p.work)
	}
}

func (m *Manager) prepareRuntime(ctx context.Context) (*preparedRuntime, error) {
	root, err := InstallRuntime(ctx, m.options)
	if err != nil {
		return nil, err
	}
	entry, err := runtimeSpec()
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "threadify-agent-")
	if err != nil {
		return nil, errors.New("Unable to prepare Threadify Agent")
	}
	if err = extractAgent(ctx, work); err != nil {
		os.RemoveAll(work)
		return nil, errors.New("Unable to unpack bundled Threadify Agent")
	}
	transport, err := localTLS(work)
	if err != nil {
		os.RemoveAll(work)
		return nil, errors.New("Unable to secure local agent connection")
	}
	return &preparedRuntime{root: root, entry: entry, work: work, transport: transport}, nil
}

func (m *Manager) run(ctx context.Context) {
	rt, err := m.prepareRuntime(ctx)
	if err != nil {
		m.set("unavailable", err.Error())
		return
	}
	defer rt.cleanup()
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			m.set("unavailable", "Threadify Agent stopped")
			return
		}
		m.set("starting", "Starting Threadify Agent")
		err = m.serve(ctx, rt.root, rt.entry, rt.work, rt.transport)
		if ctx.Err() != nil {
			m.set("unavailable", "Threadify Agent stopped")
			return
		}
		m.set("unavailable", fmt.Sprintf("Threadify Agent stopped: %v", err))
		if attempt < 2 && !waitRetryBackoff(ctx, attempt) {
			return
		}
	}
}

func waitRetryBackoff(ctx context.Context, attempt int) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Duration(attempt+1) * time.Second):
		return true
	}
}

func reserveLocalPort() (int, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	return port, nil
}

func openDiagnosticsLog(options Options) (*os.File, error) {
	// Keep bounded diagnostics private to this installation, separate from shared runtime files.
	cache, err := cacheRoot(options)
	if err != nil {
		return nil, err
	}
	logs := filepath.Join(cache, "logs")
	if err = os.MkdirAll(logs, 0700); err != nil {
		return nil, err
	}
	return os.CreateTemp(logs, "agent-*.log")
}

func (m *Manager) serve(ctx context.Context, root string, entry runtimeEntry, work string, transport *http.Transport) error {
	port, err := reserveLocalPort()
	if err != nil {
		return err
	}
	endpoint := "https://127.0.0.1:" + strconv.Itoa(port)
	runtimeConfigPath, extraEnv, err := prepareGatewayConfig(work, m.options)
	if err != nil {
		return err
	}
	command := exec.Command(filepath.Join(root, filepath.FromSlash(entry.Python)), "-I", filepath.Join(work, "launch.py"), filepath.Join(root, "packages"), work, strconv.Itoa(port), filepath.Join(work, "local.crt"), filepath.Join(work, "local.key"))
	command.Dir = work
	command.Env = childEnvironment(m.options, runtimeConfigPath, extraEnv)
	stdin, err := command.StdinPipe()
	if err != nil {
		return err
	}
	log, err := openDiagnosticsLog(m.options)
	if err != nil {
		stdin.Close()
		return err
	}
	defer log.Close()
	m.mu.Lock()
	m.diagnostics = log.Name()
	m.mu.Unlock()
	output := &boundedLog{writer: log, remaining: 1 << 20}
	command.Stdout = output
	command.Stderr = output
	if err = command.Start(); err != nil {
		stdin.Close()
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	defer func() { stdin.Close(); command.Process.Kill() }()
	return m.superviseProcess(ctx, command, stdin, exited, endpoint, transport)
}

func (m *Manager) superviseProcess(ctx context.Context, command *exec.Cmd, stdin io.Closer, exited <-chan error, endpoint string, transport *http.Transport) error {
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(90 * time.Second)
	defer deadline.Stop()
	ready := false
	for {
		select {
		case <-ctx.Done():
			stopProcessGracefully(command, stdin, exited)
			return ctx.Err()
		case err := <-exited:
			return fmt.Errorf("agent process exited: %v", err)
		case <-deadline.C:
			command.Process.Kill()
			<-exited
			return errors.New("agent startup timed out")
		case <-tick.C:
			if !ready && m.checkHealthAndMarkReady(ctx, client, endpoint, transport) {
				ready = true
				deadline.Stop()
			}
		}
	}
}

func stopProcessGracefully(command *exec.Cmd, stdin io.Closer, exited <-chan error) {
	stdin.Close()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		command.Process.Kill()
		<-exited
	}
}

func (m *Manager) checkHealthAndMarkReady(ctx context.Context, client *http.Client, endpoint string, transport *http.Transport) bool {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/healthz", nil)
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	m.mu.Lock()
	m.endpoint = endpoint
	m.transport = transport
	m.status = Status{State: "ready"}
	m.mu.Unlock()
	return true
}

const runtimeGatewayKeyEnv = "THREADIFY_AI_GATEWAY_RUNTIME_KEY"

// prepareGatewayConfig writes an ephemeral 0600 runtime config (and mTLS PEMs
// when configured via Settings -> AI) inside the agent's private work dir.
// API keys and licenses are passed only through child env vars, never in YAML.
func prepareGatewayConfig(work string, options Options) (string, map[string]string, error) {
	gw := options.Gateway
	if gw == nil || gw.BaseURL == "" {
		return options.ConfigPath, nil, nil
	}
	authMode := strings.TrimSpace(gw.Auth)
	if authMode == "" {
		authMode = "custom"
	}
	gatewayMap := map[string]any{
		"auth":     authMode,
		"base_url": strings.TrimRight(strings.TrimSpace(gw.BaseURL), "/"),
		"model":    strings.TrimSpace(gw.Model),
	}
	if cliModel := strings.TrimSpace(gw.CLIModel); cliModel != "" {
		gatewayMap["cli_model"] = cliModel
	}
	extraEnv := configureGatewayAuth(authMode, gw, gatewayMap)
	tlsMap, err := configureGatewayTLS(work, gw)
	if err != nil {
		return "", nil, err
	}
	if len(tlsMap) > 0 {
		gatewayMap["tls"] = tlsMap
	}

	// JSON is valid YAML 1.2 and parsed cleanly by yaml.safe_load in ai_gateway.py.
	doc := map[string]any{
		"ai": map[string]any{
			"enabled": gw.Enabled,
			"gateway": gatewayMap,
		},
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return "", nil, err
	}
	configFile := filepath.Join(work, "runtime-ai-config.yaml")
	if err := os.WriteFile(configFile, append(encoded, '\n'), 0600); err != nil {
		return "", nil, err
	}
	return configFile, extraEnv, nil
}

func configureGatewayAuth(authMode string, gw *GatewayConfig, gatewayMap map[string]any) map[string]string {
	extraEnv := map[string]string{}
	switch authMode {
	case "custom":
		if gw.APIKey != "" {
			gatewayMap["api_key_env"] = runtimeGatewayKeyEnv
			extraEnv[runtimeGatewayKeyEnv] = gw.APIKey
		} else if gw.APIKeyEnv != "" {
			gatewayMap["api_key_env"] = gw.APIKeyEnv
		}
	case "threadify_license":
		if gw.LicenseKey != "" {
			extraEnv["THREADIFY_LICENSE_KEY"] = gw.LicenseKey
		}
		if gw.InstallationID != "" {
			extraEnv["THREADIFY_INSTALLATION_ID"] = gw.InstallationID
		}
	}
	return extraEnv
}

func configureGatewayTLS(work string, gw *GatewayConfig) (map[string]string, error) {
	tlsMap := map[string]string{}
	if err := configureGatewayCA(work, gw, tlsMap); err != nil {
		return nil, err
	}
	if err := configureGatewayClientCert(work, gw, tlsMap); err != nil {
		return nil, err
	}
	return tlsMap, nil
}

func configureGatewayCA(work string, gw *GatewayConfig, tlsMap map[string]string) error {
	if strings.TrimSpace(gw.CACertPEM) != "" {
		caPath := filepath.Join(work, "gateway-ca.pem")
		if err := os.WriteFile(caPath, []byte(gw.CACertPEM), 0600); err != nil {
			return err
		}
		tlsMap["ca_file"] = caPath
	} else if gw.CAFile != "" {
		tlsMap["ca_file"] = gw.CAFile
	}
	return nil
}

func configureGatewayClientCert(work string, gw *GatewayConfig, tlsMap map[string]string) error {
	if strings.TrimSpace(gw.ClientCertPEM) != "" && strings.TrimSpace(gw.ClientKeyPEM) != "" {
		certPath := filepath.Join(work, "gateway-client.pem")
		keyPath := filepath.Join(work, "gateway-client-key.pem")
		if err := os.WriteFile(certPath, []byte(gw.ClientCertPEM), 0600); err != nil {
			return err
		}
		if err := os.WriteFile(keyPath, []byte(gw.ClientKeyPEM), 0600); err != nil {
			return err
		}
		tlsMap["cert_file"] = certPath
		tlsMap["key_file"] = keyPath
	} else if gw.CertFile != "" && gw.KeyFile != "" {
		tlsMap["cert_file"] = gw.CertFile
		tlsMap["key_file"] = gw.KeyFile
	}
	return nil
}

var strippedChildEnvKeys = map[string]struct{}{
	"HARNEST_DATABASE_URL": {},
	"THREADIFY_API_KEY":    {},
	"PYTHONPATH":           {},
	"PYTHONHOME":           {},
	runtimeGatewayKeyEnv:   {},
}

func childEnvironment(options Options, configPath string, extra map[string]string) []string {
	overrides := map[string]string{
		"THREADIFY_AUTH_MODE":                                "engine",
		"THREADIFY_ENGINE_URL":                               strings.TrimRight(options.EngineURL, "/"),
		"THREADIFY_GRAPHQL_URL":                              strings.TrimRight(options.EngineURL, "/") + "/graphql",
		"THREADIFY_MCP_URL":                                  strings.TrimRight(options.EngineURL, "/") + "/mcp",
		"PYTHONDONTWRITEBYTECODE":                            "1",
		"LITELLM_LOCAL_MODEL_COST_MAP":                       "True",
		"OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT": "NO_CONTENT",
		"ADK_CAPTURE_MESSAGE_CONTENT_IN_SPANS":               "false",
		"NO_PROXY":                                           "127.0.0.1,localhost",
		"no_proxy":                                           "127.0.0.1,localhost",
	}
	if configPath != "" {
		overrides["THREADIFY_CONFIG_PATH"] = configPath
	}
	for key, value := range extra {
		overrides[key] = value
	}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if shouldInheritChildEnvKey(key, overrides) {
			env = append(env, value)
		}
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env
}

func shouldInheritChildEnvKey(key string, overrides map[string]string) bool {
	if _, overridden := overrides[key]; overridden {
		return false
	}
	_, stripped := strippedChildEnvKeys[key]
	return !stripped
}

// A per-process certificate pins the child identity before any user credential is sent.
func localTLS(directory string) (*http.Transport, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	cert := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Threadify local agent"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().AddDate(10, 0, 0), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(directory, "local.crt"), certPEM, 0600); err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(directory, "local.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	return &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ResponseHeaderTimeout: 120 * time.Second, IdleConnTimeout: 90 * time.Second}, nil
}

// boundedLog bounds diagnostic storage without blocking or exposing output to Engine clients.
type boundedLog struct {
	mu        sync.Mutex
	writer    io.Writer
	remaining int
}

func (w *boundedLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	length := len(p)
	if len(p) > w.remaining {
		p = p[:w.remaining]
	}
	if len(p) > 0 {
		n, err := w.writer.Write(p)
		w.remaining -= n
		if err != nil {
			return n, err
		}
	}
	return length, nil
}
