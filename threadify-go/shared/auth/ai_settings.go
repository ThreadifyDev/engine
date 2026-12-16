package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"threadify-go/shared/registry"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxAISettingsBodyBytes = 256 << 10

// AIGatewayDefaults captures the static config.yaml / environment AI gateway
// settings supplied at Engine startup. Auth defaults to "custom".
type AIGatewayDefaults struct {
	Enabled        bool
	AgentMode      string // "local", "external", "none"
	ConfigPath     string
	Auth           string // "custom" or "threadify_license"
	RegistryURL    string
	BaseURL        string
	Model          string
	CLIModel       string
	APIKeyEnv      string
	LicenseKey     string
	InstallationID string
	CAFile         string
	CertFile       string
	KeyFile        string
}

// EffectiveAIGateway is the resolved runtime gateway configuration passed to
// the bundled agent and connection tester. It is never serialized to HTTP.
type EffectiveAIGateway struct {
	Source         string // "ui", "config", "unset"
	Enabled        bool
	Auth           string // "custom" or "threadify_license"
	BaseURL        string
	Model          string
	CLIModel       string
	APIKey         string
	APIKeyEnv      string
	LicenseKey     string
	InstallationID string
	CACertPEM      string
	ClientCertPEM  string
	ClientKeyPEM   string
	CAFile         string
	CertFile       string
	KeyFile        string
}

type AITLSCertSummary struct {
	Subject  string `json:"subject,omitempty"`
	Issuer   string `json:"issuer,omitempty"`
	NotAfter string `json:"not_after,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
}

type AITLSStatus struct {
	HasCACert      bool              `json:"has_ca_cert"`
	HasClientCert  bool              `json:"has_client_cert"`
	HasClientKey   bool              `json:"has_client_key"`
	MTLSConfigured bool              `json:"mtls_configured"`
	UsingFiles     bool              `json:"using_files,omitempty"`
	CACert         *AITLSCertSummary `json:"ca_cert,omitempty"`
	ClientCert     *AITLSCertSummary `json:"client_cert,omitempty"`
}

type AIConfigSummary struct {
	Configured     bool   `json:"configured"`
	Auth           string `json:"auth"`
	BaseURL        string `json:"base_url,omitempty"`
	Model          string `json:"model,omitempty"`
	HasAPIKey      bool   `json:"has_api_key"`
	MTLSConfigured bool   `json:"mtls_configured"`
}

type AISettings struct {
	Enabled       bool            `json:"enabled"`
	Source        string          `json:"source"`     // "ui", "config", "unset"
	AgentMode     string          `json:"agent_mode"` // "local", "external", "none"
	Auth          string          `json:"auth"`       // "custom", "threadify_license"
	BaseURL       string          `json:"base_url"`
	Model         string          `json:"model"`
	HasAPIKey     bool            `json:"has_api_key"`
	APIKeyEnv     string          `json:"api_key_env,omitempty"`
	TLS           AITLSStatus     `json:"tls"`
	ConfigDefault AIConfigSummary `json:"config_default"`
	CanManage     bool            `json:"can_manage"`
	UpdatedAt     string          `json:"updated_at,omitempty"`
}

type AISettingsUpdate struct {
	Enabled        *bool   `json:"enabled,omitempty"`
	Auth           string  `json:"auth,omitempty"`
	BaseURL        string  `json:"base_url,omitempty"`
	Model          string  `json:"model,omitempty"`
	APIKey         *string `json:"api_key,omitempty"`
	ClearAPIKey    bool    `json:"clear_api_key,omitempty"`
	CACertPEM      *string `json:"ca_cert_pem,omitempty"`
	ClearCACert    bool    `json:"clear_ca_cert,omitempty"`
	ClientCertPEM  *string `json:"client_cert_pem,omitempty"`
	ClientKeyPEM   *string `json:"client_key_pem,omitempty"`
	ClearClientTLS bool    `json:"clear_client_tls,omitempty"`
}

type AITestConnectionResult struct {
	OK         bool   `json:"ok"`
	Code       string `json:"code,omitempty"`
	StatusCode int    `json:"status_code,omitempty"`
	LatencyMs  int64  `json:"latency_ms"`
	Auth       string `json:"auth"`
	MTLS       bool   `json:"mtls"`
	Model      string `json:"model,omitempty"`
	ModelFound *bool  `json:"model_found,omitempty"`
	Message    string `json:"message"`
}

type aiSettingsRow struct {
	Enabled             bool
	Auth                string
	BaseURL             string
	Model               string
	APIKeyCiphertext    string
	CACertPEM           string
	ClientCertPEM       string
	ClientKeyCiphertext string
	UpdatedAt           time.Time
}

type aiValidationError struct {
	code    string
	message string
}

func (e *aiValidationError) Error() string { return e.message }

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func normalizeAIGatewayURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &aiValidationError{code: "invalid_base_url", message: "Gateway base URL is required."}
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", &aiValidationError{code: "invalid_base_url", message: "Gateway base URL cannot contain whitespace."}
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", &aiValidationError{code: "invalid_base_url", message: "Gateway base URL must be an HTTP(S) URL without credentials, query or fragment."}
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func parseCertSummary(pemText string) (*AITLSCertSummary, error) {
	rest := []byte(strings.TrimSpace(pemText))
	if len(rest) == 0 {
		return nil, nil
	}
	var first *AITLSCertSummary
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, &aiValidationError{code: "invalid_cert", message: "Unable to parse X.509 certificate."}
		}
		if first == nil {
			sum := sha256.Sum256(cert.Raw)
			first = &AITLSCertSummary{
				Subject:  cert.Subject.String(),
				Issuer:   cert.Issuer.String(),
				NotAfter: cert.NotAfter.UTC().Format(time.RFC3339),
				SHA256:   hex.EncodeToString(sum[:8]),
			}
		}
	}
	if first == nil {
		return nil, &aiValidationError{code: "invalid_cert", message: "Certificate must be valid PEM-encoded X.509 data."}
	}
	return first, nil
}

func readCertSummary(pemText, filePath string) *AITLSCertSummary {
	if strings.TrimSpace(pemText) == "" && filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return nil
		}
		pemText = string(raw)
	}
	summary, err := parseCertSummary(pemText)
	if err != nil {
		return nil
	}
	return summary
}

func resolveConfigTLSPath(configPath, file string) string {
	file = strings.TrimSpace(file)
	if file == "" || filepath.IsAbs(file) || configPath == "" {
		return file
	}
	return filepath.Join(filepath.Dir(configPath), file)
}

func defaultGatewayFromConfig(defaults AIGatewayDefaults) EffectiveAIGateway {
	authMode := strings.TrimSpace(defaults.Auth)
	if authMode == "" {
		authMode = "custom"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(defaults.BaseURL), "/")
	source := "unset"
	if baseURL != "" {
		source = "config"
	}
	apiKey := ""
	if authMode == "custom" && defaults.APIKeyEnv != "" {
		apiKey = strings.TrimSpace(os.Getenv(defaults.APIKeyEnv))
	}
	return EffectiveAIGateway{
		Source:         source,
		Enabled:        defaults.Enabled,
		Auth:           authMode,
		BaseURL:        baseURL,
		Model:          strings.TrimSpace(defaults.Model),
		CLIModel:       strings.TrimSpace(defaults.CLIModel),
		APIKey:         apiKey,
		APIKeyEnv:      strings.TrimSpace(defaults.APIKeyEnv),
		LicenseKey:     strings.TrimSpace(defaults.LicenseKey),
		InstallationID: strings.TrimSpace(defaults.InstallationID),
		CAFile:         resolveConfigTLSPath(defaults.ConfigPath, defaults.CAFile),
		CertFile:       resolveConfigTLSPath(defaults.ConfigPath, defaults.CertFile),
		KeyFile:        resolveConfigTLSPath(defaults.ConfigPath, defaults.KeyFile),
	}
}

func (s *BrowserService) encryptOptional(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	return s.encrypt(plain)
}

func (s *BrowserService) decryptOptional(ciphertext, label string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	plain, err := s.decrypt(ciphertext)
	if err != nil {
		return "", fmt.Errorf("decrypt stored %s: %w", label, err)
	}
	return plain, nil
}

func (s *BrowserService) queryAISettingsRow(ctx context.Context, q rowQuerier, companyID string, forUpdate bool) (*aiSettingsRow, error) {
	query := `SELECT enabled,auth,base_url,model,api_key_ciphertext,ca_cert_pem,client_cert_pem,client_key_ciphertext,updated_at
 FROM threadify_ai_settings WHERE company_id=$1 AND installation_id=$2`
	if forUpdate {
		query += " FOR UPDATE"
	}
	var row aiSettingsRow
	err := q.QueryRow(ctx, query, companyID, s.registry.InstallationID()).Scan(
		&row.Enabled, &row.Auth, &row.BaseURL, &row.Model,
		&row.APIKeyCiphertext, &row.CACertPEM, &row.ClientCertPEM, &row.ClientKeyCiphertext, &row.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ResolveEffectiveAIGateway returns the active AI gateway configuration for this
// installation (persisted UI override if present, otherwise config.yaml/env default).
func (s *BrowserService) ResolveEffectiveAIGateway(ctx context.Context, defaults AIGatewayDefaults) (EffectiveAIGateway, error) {
	row, err := s.queryAISettingsRow(ctx, s.pool, s.registry.CompanyID(), false)
	if err != nil {
		return EffectiveAIGateway{}, err
	}
	if row == nil {
		return defaultGatewayFromConfig(defaults), nil
	}
	return s.rowToEffective(row, defaults)
}

func (s *BrowserService) rowToEffective(row *aiSettingsRow, defaults AIGatewayDefaults) (EffectiveAIGateway, error) {
	apiKey, err := s.decryptOptional(row.APIKeyCiphertext, "AI API key")
	if err != nil {
		return EffectiveAIGateway{}, err
	}
	clientKey, err := s.decryptOptional(row.ClientKeyCiphertext, "AI client TLS key")
	if err != nil {
		return EffectiveAIGateway{}, err
	}
	authMode := row.Auth
	if authMode == "" {
		authMode = "custom"
	}
	return EffectiveAIGateway{
		Source:         "ui",
		Enabled:        row.Enabled,
		Auth:           authMode,
		BaseURL:        strings.TrimRight(strings.TrimSpace(row.BaseURL), "/"),
		Model:          strings.TrimSpace(row.Model),
		CLIModel:       strings.TrimSpace(defaults.CLIModel),
		APIKey:         apiKey,
		LicenseKey:     strings.TrimSpace(defaults.LicenseKey),
		InstallationID: strings.TrimSpace(defaults.InstallationID),
		CACertPEM:      row.CACertPEM,
		ClientCertPEM:  row.ClientCertPEM,
		ClientKeyPEM:   clientKey,
	}, nil
}

func buildAISettingsView(eff EffectiveAIGateway, defaults AIGatewayDefaults, canManage bool, updatedAt *time.Time) AISettings {
	cfgDefault := defaultGatewayFromConfig(defaults)
	agentMode := defaults.AgentMode
	if agentMode == "" {
		agentMode = "none"
	}

	view := AISettings{
		Enabled:       eff.Enabled,
		Source:        eff.Source,
		AgentMode:     agentMode,
		Auth:          eff.Auth,
		BaseURL:       eff.BaseURL,
		Model:         eff.Model,
		HasAPIKey:     eff.Auth != "threadify_license" && eff.APIKey != "",
		TLS:           buildAITLSStatus(eff),
		ConfigDefault: buildAIConfigSummary(cfgDefault),
		CanManage:     canManage,
	}
	if eff.Source == "config" && eff.APIKeyEnv != "" {
		view.APIKeyEnv = eff.APIKeyEnv
	}
	if updatedAt != nil && !updatedAt.IsZero() {
		view.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	}
	return view
}

func buildAITLSStatus(eff EffectiveAIGateway) AITLSStatus {
	usingFiles := eff.Source != "ui" && (eff.CAFile != "" || eff.CertFile != "" || eff.KeyFile != "")
	hasCA := strings.TrimSpace(eff.CACertPEM) != "" || eff.CAFile != ""
	hasClientCert := strings.TrimSpace(eff.ClientCertPEM) != "" || eff.CertFile != ""
	hasClientKey := strings.TrimSpace(eff.ClientKeyPEM) != "" || eff.KeyFile != ""
	return AITLSStatus{
		HasCACert:      hasCA,
		HasClientCert:  hasClientCert,
		HasClientKey:   hasClientKey,
		MTLSConfigured: hasClientCert && hasClientKey,
		UsingFiles:     usingFiles,
		CACert:         readCertSummary(eff.CACertPEM, eff.CAFile),
		ClientCert:     readCertSummary(eff.ClientCertPEM, eff.CertFile),
	}
}

func buildAIConfigSummary(cfgDefault EffectiveAIGateway) AIConfigSummary {
	return AIConfigSummary{
		Configured:     cfgDefault.BaseURL != "",
		Auth:           cfgDefault.Auth,
		BaseURL:        cfgDefault.BaseURL,
		Model:          cfgDefault.Model,
		HasAPIKey:      cfgDefault.APIKey != "" || cfgDefault.APIKeyEnv != "",
		MTLSConfigured: cfgDefault.CertFile != "" && cfgDefault.KeyFile != "",
	}
}

func (s *BrowserService) aiSettings(ctx context.Context, actor *TokenClaims, defaults AIGatewayDefaults) (AISettings, error) {
	if actor == nil || actor.CompanyID != s.registry.CompanyID() || !actorHasPermission(actor, "ai_settings.read") {
		return AISettings{}, ErrUserDenied
	}
	row, err := s.queryAISettingsRow(ctx, s.pool, actor.CompanyID, false)
	if err != nil {
		return AISettings{}, err
	}
	var eff EffectiveAIGateway
	var updatedAt *time.Time
	if row == nil {
		eff = defaultGatewayFromConfig(defaults)
	} else {
		eff, err = s.rowToEffective(row, defaults)
		if err != nil {
			return AISettings{}, err
		}
		updatedAt = &row.UpdatedAt
	}
	return buildAISettingsView(eff, defaults, actorHasPermission(actor, "ai_settings.update"), updatedAt), nil
}

func (s *BrowserService) resolveCandidateGateway(existing *aiSettingsRow, defaults AIGatewayDefaults, update AISettingsUpdate) (EffectiveAIGateway, error) {
	base, err := s.initialCandidateGateway(existing, defaults)
	if err != nil {
		return EffectiveAIGateway{}, err
	}
	eff, err := mergeCandidateGatewayFields(base, defaults, update)
	if err != nil {
		return EffectiveAIGateway{}, err
	}
	if err := validateCandidateGateway(&eff); err != nil {
		return EffectiveAIGateway{}, err
	}
	return eff, nil
}

func (s *BrowserService) initialCandidateGateway(existing *aiSettingsRow, defaults AIGatewayDefaults) (EffectiveAIGateway, error) {
	if existing != nil {
		return s.rowToEffective(existing, defaults)
	}
	return EffectiveAIGateway{
		Source:         "ui",
		Enabled:        true,
		Auth:           "custom",
		CLIModel:       strings.TrimSpace(defaults.CLIModel),
		LicenseKey:     strings.TrimSpace(defaults.LicenseKey),
		InstallationID: strings.TrimSpace(defaults.InstallationID),
	}, nil
}

func mergeCandidateGatewayFields(base EffectiveAIGateway, defaults AIGatewayDefaults, update AISettingsUpdate) (EffectiveAIGateway, error) {
	eff := EffectiveAIGateway{
		Source:         "ui",
		Enabled:        base.Enabled,
		Auth:           fallbackTrimmed(update.Auth, base.Auth),
		BaseURL:        fallbackTrimmed(update.BaseURL, base.BaseURL),
		Model:          fallbackTrimmed(update.Model, base.Model),
		CLIModel:       base.CLIModel,
		APIKey:         applyOptionalStringUpdate(base.APIKey, update.APIKey, update.ClearAPIKey),
		LicenseKey:     base.LicenseKey,
		InstallationID: base.InstallationID,
		CACertPEM:      applyOptionalStringUpdate(base.CACertPEM, update.CACertPEM, update.ClearCACert),
		ClientCertPEM:  applyOptionalStringUpdate(base.ClientCertPEM, update.ClientCertPEM, update.ClearClientTLS),
		ClientKeyPEM:   applyOptionalStringUpdate(base.ClientKeyPEM, update.ClientKeyPEM, update.ClearClientTLS),
	}
	if update.Enabled != nil {
		eff.Enabled = *update.Enabled
	}
	if eff.Auth != "custom" && eff.Auth != "threadify_license" {
		return EffectiveAIGateway{}, &aiValidationError{code: "invalid_auth", message: "Gateway auth must be custom or threadify_license."}
	}
	// Resolve threadify_license defaults against Registry's consolidated /api/ai/v1 domain.
	if eff.Auth == "threadify_license" {
		if eff.BaseURL == "" {
			eff.BaseURL = registry.AIGatewayURL(defaults.RegistryURL)
		}
		if eff.Model == "" {
			eff.Model = registry.DefaultAgentModel
		}
	}
	return eff, nil
}

func fallbackTrimmed(value, fallback string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return fallback
}

func applyOptionalStringUpdate(current string, replacement *string, clear bool) string {
	if clear {
		return ""
	}
	if replacement != nil {
		return strings.TrimSpace(*replacement)
	}
	return current
}

func validateCandidateGateway(eff *EffectiveAIGateway) error {
	if eff.Enabled || eff.BaseURL != "" {
		normalized, err := normalizeAIGatewayURL(eff.BaseURL)
		if err != nil {
			return err
		}
		eff.BaseURL = normalized
	}
	if (eff.Enabled && eff.Model == "") || strings.ContainsAny(eff.Model, " \t\r\n") {
		return &aiValidationError{code: "invalid_model", message: "Model ID must be a non-empty identifier without whitespace."}
	}
	if err := validateLicenseAuthConfig(*eff); err != nil {
		return err
	}
	return validateCandidateTLS(eff.BaseURL, eff.CACertPEM, eff.ClientCertPEM, eff.ClientKeyPEM)
}

func validateLicenseAuthConfig(eff EffectiveAIGateway) error {
	if eff.Auth != "threadify_license" {
		return nil
	}
	if eff.APIKey != "" {
		return &aiValidationError{code: "invalid_auth", message: "Threadify license auth cannot be combined with a custom API key."}
	}
	if eff.BaseURL != "" && !validBrowserURL(eff.BaseURL, false) {
		return &aiValidationError{code: "invalid_base_url", message: "Threadify license auth requires HTTPS (except on loopback)."}
	}
	if eff.LicenseKey == "" {
		return &aiValidationError{code: "license_unavailable", message: "Threadify license auth requires an active Engine license key."}
	}
	return nil
}

func validateCandidateTLS(baseURL, caCertPEM, clientCertPEM, clientKeyPEM string) error {
	if caCertPEM == "" && clientCertPEM == "" && clientKeyPEM == "" {
		return nil
	}
	if !strings.HasPrefix(baseURL, "https://") {
		return &aiValidationError{code: "tls_requires_https", message: "TLS and mTLS certificates require an https:// gateway base URL."}
	}
	if caCertPEM != "" {
		if _, err := parseCertSummary(caCertPEM); err != nil {
			return &aiValidationError{code: "invalid_ca_cert", message: "CA certificate is not valid PEM-encoded X.509 certificate data."}
		}
	}
	if (clientCertPEM == "") != (clientKeyPEM == "") {
		return &aiValidationError{code: "mtls_pair_required", message: "mTLS requires both a client certificate and its matching private key."}
	}
	if clientCertPEM != "" {
		if _, err := tls.X509KeyPair([]byte(clientCertPEM), []byte(clientKeyPEM)); err != nil {
			return &aiValidationError{code: "invalid_client_keypair", message: "Client certificate and private key do not form a valid unencrypted PEM key pair."}
		}
	}
	return nil
}

func (s *BrowserService) saveAISettings(ctx context.Context, actor *TokenClaims, defaults AIGatewayDefaults, update AISettingsUpdate) (EffectiveAIGateway, AISettings, error) {
	permittedRoles, err := s.requireCompanyPermission(actor, "ai_settings.update")
	if err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	defer tx.Rollback(ctx)

	existing, err := s.loadAISettingsRowForUpdate(ctx, tx, actor, permittedRoles)
	if err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	eff, err := s.resolveCandidateGateway(existing, defaults, update)
	if err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	now := s.now().UTC()
	if err := s.upsertAISettingsRow(ctx, tx, actor, eff, now); err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	return eff, buildAISettingsView(eff, defaults, true, &now), nil
}

func (s *BrowserService) loadAISettingsRowForUpdate(ctx context.Context, tx pgx.Tx, actor *TokenClaims, permittedRoles []string) (*aiSettingsRow, error) {
	var (
		authOK   bool
		hasRow   bool
		row      aiSettingsRow
		updAtPtr *time.Time
	)
	err := tx.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		cur AS (
			SELECT enabled,auth,base_url,model,api_key_ciphertext,ca_cert_pem,client_cert_pem,client_key_ciphertext,updated_at
			  FROM threadify_ai_settings
			 WHERE EXISTS (SELECT 1 FROM auth_ok)
			   AND company_id = $5 AND installation_id = $6
			 FOR UPDATE
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM cur),
		       COALESCE((SELECT enabled FROM cur), false),
		       COALESCE((SELECT auth FROM cur), ''),
		       COALESCE((SELECT base_url FROM cur), ''),
		       COALESCE((SELECT model FROM cur), ''),
		       COALESCE((SELECT api_key_ciphertext FROM cur), ''),
		       COALESCE((SELECT ca_cert_pem FROM cur), ''),
		       COALESCE((SELECT client_cert_pem FROM cur), ''),
		       COALESCE((SELECT client_key_ciphertext FROM cur), ''),
		       (SELECT updated_at FROM cur)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, s.registry.InstallationID(),
	).Scan(
		&authOK, &hasRow,
		&row.Enabled, &row.Auth, &row.BaseURL, &row.Model,
		&row.APIKeyCiphertext, &row.CACertPEM, &row.ClientCertPEM, &row.ClientKeyCiphertext, &updAtPtr,
	)
	if err != nil {
		return nil, err
	}
	if !authOK {
		return nil, ErrUserDenied
	}
	if !hasRow {
		return nil, nil
	}
	if updAtPtr != nil {
		row.UpdatedAt = *updAtPtr
	}
	return &row, nil
}

func (s *BrowserService) upsertAISettingsRow(ctx context.Context, tx pgx.Tx, actor *TokenClaims, eff EffectiveAIGateway, now time.Time) error {
	apiKeyCipher, err := s.encryptOptional(eff.APIKey)
	if err != nil {
		return err
	}
	clientKeyCipher, err := s.encryptOptional(eff.ClientKeyPEM)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO threadify_ai_settings(
 company_id,installation_id,enabled,auth,base_url,model,api_key_ciphertext,ca_cert_pem,client_cert_pem,client_key_ciphertext,updated_by,updated_at
 ) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
 ON CONFLICT(installation_id) DO UPDATE SET
 enabled=EXCLUDED.enabled, auth=EXCLUDED.auth, base_url=EXCLUDED.base_url, model=EXCLUDED.model,
 api_key_ciphertext=EXCLUDED.api_key_ciphertext, ca_cert_pem=EXCLUDED.ca_cert_pem,
 client_cert_pem=EXCLUDED.client_cert_pem, client_key_ciphertext=EXCLUDED.client_key_ciphertext,
 updated_by=EXCLUDED.updated_by, updated_at=EXCLUDED.updated_at`,
		actor.CompanyID, s.registry.InstallationID(), eff.Enabled, eff.Auth, eff.BaseURL, eff.Model,
		apiKeyCipher, eff.CACertPEM, eff.ClientCertPEM, clientKeyCipher, actor.UserID, now,
	)
	return err
}

func (s *BrowserService) resetAISettings(ctx context.Context, actor *TokenClaims, defaults AIGatewayDefaults) (EffectiveAIGateway, AISettings, error) {
	if actor == nil || actor.CompanyID != s.registry.CompanyID() {
		return EffectiveAIGateway{}, AISettings{}, ErrUserDenied
	}
	permittedRoles := rolesGrantingPermission("ai_settings.update")
	if len(permittedRoles) == 0 {
		return EffectiveAIGateway{}, AISettings{}, ErrUserDenied
	}
	var authOK bool
	err := s.pool.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		del AS (
			DELETE FROM threadify_ai_settings
			 WHERE company_id = $5 AND installation_id = $6 AND EXISTS (SELECT 1 FROM auth_ok)
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, s.registry.InstallationID(),
	).Scan(&authOK)
	if err != nil {
		return EffectiveAIGateway{}, AISettings{}, err
	}
	if !authOK {
		return EffectiveAIGateway{}, AISettings{}, ErrUserDenied
	}
	eff := defaultGatewayFromConfig(defaults)
	return eff, buildAISettingsView(eff, defaults, true, nil), nil
}

func readOptionalPEM(inline, path, errCode, errMsg string) ([]byte, error) {
	if inline != "" {
		return []byte(inline), nil
	}
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &aiValidationError{code: errCode, message: errMsg}
	}
	return raw, nil
}

func buildGatewayTransport(eff EffectiveAIGateway) (*http.Transport, bool, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	rootCAs, err := loadGatewayRootCAs(eff)
	if err != nil {
		return nil, false, err
	}
	tlsCfg.RootCAs = rootCAs

	clientCert, err := loadGatewayClientCert(eff)
	if err != nil {
		return nil, false, err
	}
	mtlsUsed := clientCert != nil
	if mtlsUsed {
		tlsCfg.Certificates = []tls.Certificate{*clientCert}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = tlsCfg
	transport.ResponseHeaderTimeout = 10 * time.Second
	return transport, mtlsUsed, nil
}

func loadGatewayRootCAs(eff EffectiveAIGateway) (*x509.CertPool, error) {
	caPEM, err := readOptionalPEM(eff.CACertPEM, eff.CAFile, "tls_ca_unreadable", "Unable to read configured CA certificate file.")
	if err != nil || len(caPEM) == 0 {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, &aiValidationError{code: "invalid_ca_cert", message: "CA certificate file does not contain valid PEM X.509 certificates."}
	}
	return pool, nil
}

func loadGatewayClientCert(eff EffectiveAIGateway) (*tls.Certificate, error) {
	if (eff.ClientCertPEM == "" && eff.CertFile == "") != (eff.ClientKeyPEM == "" && eff.KeyFile == "") {
		return nil, &aiValidationError{code: "mtls_pair_required", message: "Both client certificate and key are required for mTLS."}
	}
	clientCertPEM, err := readOptionalPEM(eff.ClientCertPEM, eff.CertFile, "tls_client_unreadable", "Unable to read configured client certificate file.")
	if err != nil {
		return nil, err
	}
	clientKeyPEM, err := readOptionalPEM(eff.ClientKeyPEM, eff.KeyFile, "tls_client_unreadable", "Unable to read configured client private key file.")
	if err != nil || len(clientCertPEM) == 0 {
		return nil, err
	}
	pair, err := tls.X509KeyPair(clientCertPEM, clientKeyPEM)
	if err != nil {
		return nil, &aiValidationError{code: "invalid_client_keypair", message: "Client certificate and private key could not be loaded."}
	}
	return &pair, nil
}

func (s *BrowserService) testAIGateway(ctx context.Context, actor *TokenClaims, defaults AIGatewayDefaults, candidate *AISettingsUpdate) (AITestConnectionResult, error) {
	permittedRoles, err := s.requireCompanyPermission(actor, "ai_settings.update")
	if err != nil {
		return AITestConnectionResult{}, err
	}
	existing, err := s.loadAISettingsRowForTest(ctx, actor, permittedRoles)
	if err != nil {
		return AITestConnectionResult{}, err
	}
	eff, err := s.resolveGatewayForTest(existing, defaults, candidate)
	if err != nil {
		return AITestConnectionResult{}, err
	}
	transport, mtlsUsed, err := buildGatewayTransport(eff)
	if err != nil {
		return AITestConnectionResult{}, err
	}
	defer transport.CloseIdleConnections()

	authHeader, err := resolveGatewayAuthHeader(eff)
	if err != nil {
		return AITestConnectionResult{}, err
	}
	return executeGatewayConnectionProbe(ctx, transport, eff, authHeader, mtlsUsed)
}

func (s *BrowserService) loadAISettingsRowForTest(ctx context.Context, actor *TokenClaims, permittedRoles []string) (*aiSettingsRow, error) {
	var (
		authOK   bool
		hasRow   bool
		row      aiSettingsRow
		updAtPtr *time.Time
	)
	err := s.pool.QueryRow(ctx, `
		WITH auth_ok AS (
			SELECT 1
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $1 AND r.principal_type = $2 AND r.role_name = ANY($3)
			        AND (
			            ($2 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $1 AND company_id = $4 AND status = 'active'))
			            OR ($2 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $1 AND company_id = $4 AND is_active))
			        )
			 )
		),
		cur AS (
			SELECT enabled,auth,base_url,model,api_key_ciphertext,ca_cert_pem,client_cert_pem,client_key_ciphertext,updated_at
			  FROM threadify_ai_settings
			 WHERE EXISTS (SELECT 1 FROM auth_ok)
			   AND company_id = $4 AND installation_id = $5
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM cur),
		       COALESCE((SELECT enabled FROM cur), false),
		       COALESCE((SELECT auth FROM cur), ''),
		       COALESCE((SELECT base_url FROM cur), ''),
		       COALESCE((SELECT model FROM cur), ''),
		       COALESCE((SELECT api_key_ciphertext FROM cur), ''),
		       COALESCE((SELECT ca_cert_pem FROM cur), ''),
		       COALESCE((SELECT client_cert_pem FROM cur), ''),
		       COALESCE((SELECT client_key_ciphertext FROM cur), ''),
		       (SELECT updated_at FROM cur)`,
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, s.registry.InstallationID(),
	).Scan(
		&authOK, &hasRow,
		&row.Enabled, &row.Auth, &row.BaseURL, &row.Model,
		&row.APIKeyCiphertext, &row.CACertPEM, &row.ClientCertPEM, &row.ClientKeyCiphertext, &updAtPtr,
	)
	if err != nil {
		return nil, err
	}
	if !authOK {
		return nil, ErrUserDenied
	}
	if !hasRow {
		return nil, nil
	}
	if updAtPtr != nil {
		row.UpdatedAt = *updAtPtr
	}
	return &row, nil
}

func (s *BrowserService) resolveGatewayForTest(existing *aiSettingsRow, defaults AIGatewayDefaults, candidate *AISettingsUpdate) (EffectiveAIGateway, error) {
	var (
		eff EffectiveAIGateway
		err error
	)
	switch {
	case candidate != nil && hasCandidateFields(*candidate):
		eff, err = s.resolveCandidateGateway(existing, defaults, *candidate)
	case existing != nil:
		eff, err = s.rowToEffective(existing, defaults)
	default:
		eff = defaultGatewayFromConfig(defaults)
	}
	if err != nil {
		return EffectiveAIGateway{}, err
	}
	if eff.BaseURL == "" {
		return EffectiveAIGateway{}, &aiValidationError{code: "not_configured", message: "Configure a gateway base URL before testing the connection."}
	}
	eff.BaseURL, err = normalizeAIGatewayURL(eff.BaseURL)
	return eff, err
}

func resolveGatewayAuthHeader(eff EffectiveAIGateway) (string, error) {
	if eff.Auth == "threadify_license" {
		if eff.LicenseKey == "" {
			return "", &aiValidationError{code: "license_unavailable", message: "Engine license key is required for Threadify Cloud gateway auth."}
		}
		return "Bearer " + eff.LicenseKey, nil
	}
	if eff.APIKey != "" {
		return "Bearer " + eff.APIKey, nil
	}
	return "", nil
}

func applyGatewayProbeHeaders(req *http.Request, eff EffectiveAIGateway, authHeader string) {
	req.Header.Set("Accept", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	if eff.Auth == "threadify_license" && eff.InstallationID != "" {
		req.Header.Set("X-Threadify-Installation-ID", eff.InstallationID)
	}
}

func executeGatewayConnectionProbe(ctx context.Context, transport *http.Transport, eff EffectiveAIGateway, authHeader string, mtlsUsed bool) (AITestConnectionResult, error) {
	client := &http.Client{
		Transport:     transport,
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	start := time.Now()
	mtlsTag := ""
	if mtlsUsed {
		mtlsTag = " over mTLS"
	}
	makeResult := func(ok bool, code string, status int, modelFound *bool, msg string) AITestConnectionResult {
		return AITestConnectionResult{
			OK: ok, Code: code, StatusCode: status, LatencyMs: time.Since(start).Milliseconds(),
			Auth: eff.Auth, MTLS: mtlsUsed, Model: eff.Model, ModelFound: modelFound, Message: msg,
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, eff.BaseURL+"/models", nil)
	if err != nil {
		return AITestConnectionResult{}, &aiValidationError{code: "invalid_base_url", message: "Invalid gateway URL."}
	}
	applyGatewayProbeHeaders(req, eff, authHeader)

	resp, err := client.Do(req)
	if err != nil {
		code, msg := classifyGatewayError(err, mtlsUsed)
		return makeResult(false, code, 0, nil, msg), nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	resp.Body.Close()

	statusCode := resp.StatusCode
	// Some minimal OpenAI-compatible gateways only serve /chat/completions and return 404/405 for /models.
	if (statusCode == http.StatusNotFound || statusCode == http.StatusMethodNotAllowed) && eff.Model != "" {
		if probeStatus, ok := probeGatewayChatCompletions(ctx, client, eff, authHeader); ok {
			found := true
			return makeResult(true, "", probeStatus, &found, fmt.Sprintf("Connected to gateway%s via /chat/completions.", mtlsTag)), nil
		} else if probeStatus != 0 {
			statusCode = probeStatus
		}
	}

	if errRes, failed := classifyGatewayHTTPStatus(statusCode, makeResult); failed {
		return errRes, nil
	}
	modelFound := detectListedModel(body, eff.Model)
	return makeResult(true, "", statusCode, modelFound, formatGatewayConnectMessage(mtlsTag, eff.Model, modelFound)), nil
}

func probeGatewayChatCompletions(ctx context.Context, client *http.Client, eff EffectiveAIGateway, authHeader string) (int, bool) {
	probePayload, _ := json.Marshal(map[string]any{
		"model":      eff.Model,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		"max_tokens": 1,
	})
	probeReq, err := http.NewRequestWithContext(ctx, http.MethodPost, eff.BaseURL+"/chat/completions", bytes.NewReader(probePayload))
	if err != nil {
		return 0, false
	}
	probeReq.Header.Set("Content-Type", "application/json")
	applyGatewayProbeHeaders(probeReq, eff, authHeader)
	probeResp, err := client.Do(probeReq)
	if err != nil {
		return 0, false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(probeResp.Body, 16<<10))
	probeResp.Body.Close()
	return probeResp.StatusCode, probeResp.StatusCode >= 200 && probeResp.StatusCode < 300
}

func classifyGatewayHTTPStatus(statusCode int, makeResult func(bool, string, int, *bool, string) AITestConnectionResult) (AITestConnectionResult, bool) {
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return makeResult(false, "auth_failed", statusCode, nil,
			fmt.Sprintf("Gateway rejected authentication (HTTP %d). Check your API key, license, or mTLS client certificate policy.", statusCode)), true
	case statusCode >= 300 && statusCode < 400:
		return makeResult(false, "redirect_rejected", statusCode, nil,
			fmt.Sprintf("Gateway returned an HTTP %d redirect. Redirects are disabled; enter the final gateway URL.", statusCode)), true
	case statusCode < 200 || statusCode >= 300:
		return makeResult(false, "gateway_http_error", statusCode, nil,
			fmt.Sprintf("Gateway returned HTTP %d. Verify the API prefix (usually /v1) and model configuration.", statusCode)), true
	default:
		return AITestConnectionResult{}, false
	}
}

func detectListedModel(body []byte, model string) *bool {
	var modelList struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if model == "" || json.Unmarshal(body, &modelList) != nil || len(modelList.Data) == 0 {
		return nil
	}
	found := false
	for _, item := range modelList.Data {
		if item.ID == model {
			found = true
			break
		}
	}
	return &found
}

func formatGatewayConnectMessage(mtlsTag, model string, modelFound *bool) string {
	if modelFound == nil {
		return fmt.Sprintf("Connected to AI gateway%s.", mtlsTag)
	}
	if *modelFound {
		return fmt.Sprintf("Connected to AI gateway%s; model %q is available.", mtlsTag, model)
	}
	return fmt.Sprintf("Connected to AI gateway%s, but model %q was not listed by /models.", mtlsTag, model)
}

func hasCandidateFields(u AISettingsUpdate) bool {
	return hasCandidateCoreFields(u) || hasCandidateTLSFields(u)
}

func hasCandidateCoreFields(u AISettingsUpdate) bool {
	return u.Enabled != nil || u.Auth != "" || u.BaseURL != "" || u.Model != "" || u.APIKey != nil || u.ClearAPIKey
}

func hasCandidateTLSFields(u AISettingsUpdate) bool {
	return u.CACertPEM != nil || u.ClearCACert || u.ClientCertPEM != nil || u.ClientKeyPEM != nil || u.ClearClientTLS
}

func classifyGatewayError(err error, mtlsUsed bool) (string, string) {
	if code, msg, ok := classifyTypedGatewayError(err); ok {
		return code, msg
	}
	return classifyGatewayErrorMessage(strings.ToLower(err.Error()), mtlsUsed)
}

func classifyTypedGatewayError(err error) (string, string, bool) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", "Connection to AI gateway timed out after 10 seconds.", true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout", "Connection to AI gateway timed out.", true
	}
	var unknownAuth x509.UnknownAuthorityError
	if errors.As(err, &unknownAuth) {
		return "tls_ca_error", "TLS certificate verification failed: server certificate is signed by an unknown CA. Provide the gateway's CA certificate PEM.", true
	}
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return "tls_hostname_error", "TLS hostname verification failed: the server certificate does not match the gateway hostname.", true
	}
	var certInvalid x509.CertificateInvalidError
	if errors.As(err, &certInvalid) {
		return "tls_cert_invalid", "TLS certificate is expired or invalid.", true
	}
	return "", "", false
}

func classifyGatewayErrorMessage(lower string, mtlsUsed bool) (string, string) {
	if strings.Contains(lower, "certificate required") || strings.Contains(lower, "bad certificate") || strings.Contains(lower, "unknown ca") {
		if mtlsUsed {
			return "tls_client_cert_error", "mTLS handshake rejected by gateway. Verify the client certificate is signed by a CA trusted by the gateway and has clientAuth usage."
		}
		return "tls_client_cert_error", "Gateway requires a client certificate (mTLS). Provide both a client certificate and private key."
	}
	if strings.Contains(lower, "tls:") || strings.Contains(lower, "x509:") {
		return "tls_error", "TLS handshake failed while connecting to the gateway."
	}
	return "connection_failed", "Could not reach the AI gateway. Check the URL, port, and network connectivity from the Engine."
}

func decodeAIBody(w http.ResponseWriter, r *http.Request, out any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAISettingsBodyBytes))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return false
	}
	return errors.Is(d.Decode(&struct{}{}), io.EOF)
}

func (s *BrowserService) writeAIError(w http.ResponseWriter, err error) {
	var valErr *aiValidationError
	if errors.As(err, &valErr) {
		browserJSON(w, http.StatusBadRequest, map[string]any{"error": valErr.code, "message": valErr.message})
		return
	}
	s.userError(w, err)
}

// AISettingsHandler serves /v1/engine/settings/ai and /v1/engine/settings/ai/test
// inside browser CSRF and Registry authorization middleware.
func (s *BrowserService) AISettingsHandler(defaults AIGatewayDefaults, onChange func(EffectiveAIGateway), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path != "/v1/engine/settings/ai" && r.URL.Path != "/v1/engine/settings/ai/test") || isReadMethod(r) {
			next.ServeHTTP(w, r)
			return
		}
		actor, err := s.managementActor(r)
		if err != nil || actor == nil {
			browserError(w, http.StatusUnauthorized, "authentication_required")
			return
		}
		w.Header().Set("Cache-Control", "no-store")

		if r.URL.Path == "/v1/engine/settings/ai/test" {
			s.handleAISettingsTest(w, r, actor, defaults)
			return
		}
		// Reads are the aiSettings GraphQL query.
		s.handleAISettingsMutation(w, r, actor, defaults, onChange)
	})
}

func (s *BrowserService) handleAISettingsTest(w http.ResponseWriter, r *http.Request, actor *TokenClaims, defaults AIGatewayDefaults) {
	if r.Method != http.MethodPost {
		browserError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	var candidate AISettingsUpdate
	if r.Body != nil && r.ContentLength != 0 && !decodeAIBody(w, r, &candidate) {
		browserError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	result, err := s.testAIGateway(r.Context(), actor, defaults, &candidate)
	if err != nil {
		s.writeAIError(w, err)
		return
	}
	browserJSON(w, http.StatusOK, result)
}

func (s *BrowserService) handleAISettingsMutation(w http.ResponseWriter, r *http.Request, actor *TokenClaims, defaults AIGatewayDefaults, onChange func(EffectiveAIGateway)) {
	switch r.Method {
	case http.MethodPut:
		var body AISettingsUpdate
		if !decodeAIBody(w, r, &body) {
			browserError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		eff, view, err := s.saveAISettings(r.Context(), actor, defaults, body)
		if err != nil {
			s.writeAIError(w, err)
			return
		}
		notifyGatewayChange(onChange, eff)
		browserJSON(w, http.StatusOK, view)
	case http.MethodDelete:
		eff, view, err := s.resetAISettings(r.Context(), actor, defaults)
		if err != nil {
			s.userError(w, err)
			return
		}
		notifyGatewayChange(onChange, eff)
		browserJSON(w, http.StatusOK, view)
	default:
		browserError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

func notifyGatewayChange(onChange func(EffectiveAIGateway), eff EffectiveAIGateway) {
	if onChange != nil {
		onChange(eff)
	}
}
