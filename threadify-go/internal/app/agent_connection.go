package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/registry"

	"github.com/threadify/engine/internal/agentbundle"
	"github.com/threadify/engine/internal/config"
	"go.uber.org/zap"
)

// agentStatus is the public capability rulebook; it contains no connection secrets.
type agentStatus struct {
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"`
	Mode    string `json:"mode"`
}

// externalAgentURL returns the external agent origin from THREADIFY_AGENT_URL or ai.agent.url.
func externalAgentURL(cfg *config.Config) string {
	if value, exists := os.LookupEnv("THREADIFY_AGENT_URL"); exists {
		return strings.TrimSpace(value)
	}
	if cfg.AI != nil && strings.TrimSpace(cfg.AI.Agent.URL) != "" {
		return strings.TrimSpace(cfg.AI.Agent.URL)
	}
	return ""
}

func isAIDisabled(cfg *config.Config) bool {
	return cfg.AI != nil && cfg.AI.Enabled != nil && !*cfg.AI.Enabled
}

// ValidateAgentConfiguration fails before opening databases or downloading files.
func ValidateAgentConfiguration(cfg *config.Config) error {
	external := externalAgentURL(cfg)
	if cfg.WithAgent && external != "" {
		return errors.New("choose --with-agent or an external ai.agent.url/THREADIFY_AGENT_URL, not both")
	}
	if cfg.WithAgent && cfg.RuntimeMode == "writer" {
		return errors.New("--with-agent is unavailable in writer mode")
	}
	if isAIDisabled(cfg) {
		if cfg.WithAgent {
			return errors.New("--with-agent conflicts with ai.enabled: false")
		}
		return nil
	}
	if external != "" {
		if _, err := validAgentURL(external); err != nil {
			return fmt.Errorf("invalid external agent configuration: %w", err)
		}
	}
	return nil
}

type agentConnection struct {
	mu        sync.RWMutex
	startOnce sync.Once
	started   bool
	parentCtx context.Context
	engineURL string
	cfg       *config.Config
	logger    *zap.Logger
	state     agentStatus
	url       string
	gateway   *agentbundle.GatewayConfig
	local     *agentbundle.Manager
	localStop context.CancelFunc
	proxy     http.Handler
	cancel    context.CancelFunc
	client    *http.Client
}

func newAgentConnection(cfg *config.Config, logger *zap.Logger) *agentConnection {
	a := &agentConnection{cfg: cfg, logger: logger, state: agentStatus{Status: "disabled", Mode: "none"}}
	if cfg.RuntimeMode == "writer" || (cfg.AI != nil && cfg.AI.Enabled != nil && !*cfg.AI.Enabled) {
		return a
	}
	if cfg.WithAgent {
		a.state = agentStatus{Enabled: true, Status: "starting", Mode: "local"}
	} else if endpoint := externalAgentURL(cfg); endpoint != "" {
		a.url = endpoint
		a.state = agentStatus{Enabled: true, Status: "starting", Mode: "external"}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		a.client = &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		a.proxy = agentProxyWithTransport(endpoint, transport)
	}
	return a
}

func (a *agentConnection) mode() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state.Mode
}

func (a *agentConnection) start(ctx context.Context, engineURL string) {
	a.startOnce.Do(func() {
		a.mu.Lock()
		a.parentCtx = ctx
		a.engineURL = engineURL
		a.started = true
		mode := a.state.Mode
		enabled := a.state.Enabled
		a.mu.Unlock()
		if !enabled && mode != "local" {
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		a.mu.Lock()
		a.cancel = cancel
		a.parentCtx = ctx
		a.mu.Unlock()
		if mode == "external" {
			go a.watchExternal(ctx)
			return
		}
		if mode == "local" {
			a.restartLocalLocked(ctx)
		}
	})
}

func (a *agentConnection) ApplyGateway(gw *agentbundle.GatewayConfig) {
	a.mu.Lock()
	a.gateway = gw
	started, ctx, mode := a.started, a.parentCtx, a.state.Mode
	if !started && mode == "local" && gw != nil && !gw.Enabled {
		a.state.Enabled = false
		a.state.Status = "disabled"
	}
	a.mu.Unlock()
	if started && mode == "local" && ctx != nil {
		a.restartLocalLocked(ctx)
	}
}

func (a *agentConnection) restartLocalLocked(parentCtx context.Context) {
	a.mu.Lock()
	prevLocal := a.local
	prevStop := a.localStop
	gw := a.gateway
	engineURL := a.engineURL
	a.local = nil
	a.localStop = nil
	if gw != nil && !gw.Enabled {
		a.state.Enabled = false
		a.state.Status = "disabled"
		a.mu.Unlock()
		if prevStop != nil {
			prevStop()
		}
		if prevLocal != nil {
			_ = prevLocal.Close()
		}
		return
	}
	a.state.Enabled = true
	a.state.Status = "starting"
	a.mu.Unlock()

	if prevStop != nil {
		prevStop()
	}
	if prevLocal != nil {
		_ = prevLocal.Close()
	}

	localCtx, localStop := context.WithCancel(parentCtx)
	manager, err := agentbundle.New(agentbundle.Options{
		ConfigPath: a.cfg.ConfigPath, EngineURL: engineURL, Version: a.cfg.AgentVersion,
		CacheDir: a.cfg.AgentCacheDir, ArchivePath: a.cfg.AgentRuntimeArchive,
		Gateway: gw,
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		localStop()
		a.state.Status = "unavailable"
		a.logger.Warn("local Threadify agent could not initialize", zap.Error(err))
		return
	}
	a.local = manager
	a.localStop = localStop
	manager.Start(localCtx)
	go a.watchLocal(localCtx, manager)
}

func (a *agentConnection) watchLocal(ctx context.Context, manager *agentbundle.Manager) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	previous := ""
	for {
		state := manager.Status()
		if state.State != previous {
			previous = state.State
			fields := []zap.Field{zap.String("status", state.State)}
			if state.State == "unavailable" {
				fields = append(fields, zap.String("detail", state.Message), zap.String("diagnostics", manager.DiagnosticsPath()))
				a.logger.Warn("Threadify agent unavailable; fix the cause and restart the Engine", fields...)
			} else {
				a.logger.Info("Threadify agent status changed", fields...)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *agentConnection) watchExternal(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		status := "unavailable"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(a.url, "/")+"/healthz", nil)
		if err == nil {
			resp, requestErr := a.client.Do(req)
			if requestErr == nil {
				if resp.StatusCode == http.StatusOK {
					status = "ready"
				}
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
		}
		a.mu.Lock()
		a.state.Status = status
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *agentConnection) snapshot() agentStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := a.state
	if a.local != nil {
		state.Status = a.local.Status().State
	}
	return state
}

func (a *agentConnection) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	local, proxy := a.local, a.proxy
	a.mu.RUnlock()
	if local != nil {
		if endpoint, transport := local.Endpoint(); endpoint != "" {
			agentProxyWithTransport(endpoint, transport).ServeHTTP(w, r)
			return
		}
	} else if proxy != nil {
		proxy.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusServiceUnavailable)
	message := "Threadify agent is starting or unavailable. Try again shortly."
	if !a.snapshot().Enabled {
		message = "Threadify agent is disabled."
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (a *agentConnection) close() error {
	a.mu.RLock()
	cancel, localStop, local := a.cancel, a.localStop, a.local
	a.mu.RUnlock()
	if localStop != nil {
		localStop()
	}
	if cancel != nil {
		cancel()
	}
	if a.client != nil {
		a.client.CloseIdleConnections()
	}
	if local != nil {
		return local.Close()
	}
	return nil
}

// StartAgent is called only after binding the Engine listener, so the child can
// safely call back into this Engine using its actual address (including port 0).
func (a *App) StartAgent(ctx context.Context, engineURL string) {
	if a.agent != nil {
		a.agent.start(ctx, engineURL)
	}
}

func hasExplicitGatewayConfig(ai *config.AIConfig) bool {
	gw := ai.Gateway
	return gw.Auth != "" || gw.BaseURL != "" || gw.APIKeyEnv != "" ||
		gw.TLS.CAFile != "" || gw.TLS.CertFile != "" || gw.TLS.KeyFile != ""
}

// buildAIGatewayDefaults supplies the licensed bundled agent with a Registry route
// before saved workspace settings are applied. Explicit custom gateways stay isolated.
func buildAIGatewayDefaults(cfg *config.Config, installationID, agentMode string) sharedauth.AIGatewayDefaults {
	ai := cfg.AI
	if ai == nil {
		ai = &config.AIConfig{}
	}
	gw := ai.Gateway
	license := cfg.Registry.EffectiveLicenseKey()
	enabled := !isAIDisabled(cfg)
	// Never infer license auth for a partial custom endpoint or certificate setup.
	if agentMode == "local" && enabled && strings.TrimSpace(license) != "" && !hasExplicitGatewayConfig(ai) {
		gw.Auth = "threadify_license"
		gw.BaseURL = registry.AIGatewayURL(cfg.Registry.URL)
		if gw.Model == "" {
			gw.Model = registry.DefaultAgentModel
		}
	}
	if gw.Auth == "" {
		gw.Auth = "custom"
	}
	return sharedauth.AIGatewayDefaults{
		Enabled:        enabled,
		AgentMode:      agentMode,
		ConfigPath:     cfg.ConfigPath,
		Auth:           strings.TrimSpace(gw.Auth),
		RegistryURL:    cfg.Registry.EffectiveURL(),
		LicenseKey:     license,
		InstallationID: installationID,
		BaseURL:        gw.BaseURL,
		Model:          gw.Model,
		CLIModel:       gw.CLIModel,
		APIKeyEnv:      gw.APIKeyEnv,
		CAFile:         gw.TLS.CAFile,
		CertFile:       gw.TLS.CertFile,
		KeyFile:        gw.TLS.KeyFile,
	}
}

func toBundleGateway(eff sharedauth.EffectiveAIGateway) *agentbundle.GatewayConfig {
	return &agentbundle.GatewayConfig{
		Enabled:        eff.Enabled,
		Auth:           eff.Auth,
		BaseURL:        eff.BaseURL,
		Model:          eff.Model,
		CLIModel:       eff.CLIModel,
		APIKey:         eff.APIKey,
		APIKeyEnv:      eff.APIKeyEnv,
		LicenseKey:     eff.LicenseKey,
		InstallationID: eff.InstallationID,
		CACertPEM:      eff.CACertPEM,
		ClientCertPEM:  eff.ClientCertPEM,
		ClientKeyPEM:   eff.ClientKeyPEM,
		CAFile:         eff.CAFile,
		CertFile:       eff.CertFile,
		KeyFile:        eff.KeyFile,
	}
}
