package billing

import (
	"errors"
	"fmt"

	"threadify-go/shared/config"
	"threadify-go/shared/domain"
)

type InvoiceProvider interface {
	Name() string
	SkipInvoicing() bool
	IssueTopupInvoice(snapshot *domain.BillingSnapshot) (*domain.InvoiceResult, error)
	CreateCheckoutSession(params domain.CheckoutSessionParams) (string, error)
}

type WebhookProvider interface {
	Name() string
	SignatureHeader() string
	VerifyAndParse(body []byte, signature string) (*domain.WebhookEvent, error)
}

type BillingProvider interface {
	InvoiceProvider
	WebhookProvider
}

var ErrCheckoutUnavailable = errors.New("billing checkout unavailable")

type ProviderFactory interface {
	Name() string
	Build(cfg config.BillingConfig) (BillingProvider, error)
}

// InitializeProvider returns the disabled no-op provider; all live payments route through Registry and Fused Unified Apps.
func InitializeProvider(cfg config.BillingConfig) (BillingProvider, error) {
	if cfg.Provider == "" || cfg.Provider == "noop" {
		return NewNoOpBillingProvider(), nil
	}

	return nil, fmt.Errorf("billing: only noop is available")
}

type NoOpBillingProvider struct{}

func NewNoOpBillingProvider() BillingProvider {
	return &NoOpBillingProvider{}
}

func (p *NoOpBillingProvider) Name() string            { return "noop" }
func (p *NoOpBillingProvider) SkipInvoicing() bool     { return true }
func (p *NoOpBillingProvider) SignatureHeader() string { return "" }

func (p *NoOpBillingProvider) IssueTopupInvoice(_ *domain.BillingSnapshot) (*domain.InvoiceResult, error) {
	return &domain.InvoiceResult{ExternalInvoiceID: "", ProviderName: "noop"}, nil
}

func (p *NoOpBillingProvider) VerifyAndParse(body []byte, _ string) (*domain.WebhookEvent, error) {
	_ = body
	return nil, nil
}

func (p *NoOpBillingProvider) CreateCheckoutSession(_ domain.CheckoutSessionParams) (string, error) {
	return "", ErrCheckoutUnavailable
}
