package enginehelper

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/threadify/engine/internal/app"
	"github.com/threadify/engine/internal/config"

	"go.uber.org/zap"
)

type EngineApp struct {
	BaseURL string
	Client  *http.Client

	ts  *httptest.Server
	app *app.App
	cfg *config.Config
}

func StartApp(ctx context.Context, cfg *config.Config, logger *zap.Logger) (*EngineApp, error) {
	a, err := app.New(ctx, cfg, logger)
	if err != nil {
		return nil, fmt.Errorf("app new: %w", err)
	}

	ts := httptest.NewUnstartedServer(a.Handler)
	ts.Config.Protocols = new(http.Protocols)
	ts.Config.Protocols.SetHTTP1(true)
	ts.Config.Protocols.SetHTTP2(true)
	ts.Config.Protocols.SetUnencryptedHTTP2(true)
	ts.Start()

	return &EngineApp{
		BaseURL: ts.URL,
		Client:  ts.Client(),
		ts:      ts,
		app:     a,
		cfg:     cfg,
	}, nil
}

func (ea *EngineApp) NATSConfig() *config.NATSConfig {
	return &ea.cfg.NATS
}

func (ea *EngineApp) Stop(ctx context.Context) {
	if ea.ts != nil {
		ea.ts.Close()
	}
	if ea.app != nil {
		ea.app.Close(ctx)
	}
}
