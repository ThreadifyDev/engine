package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/threadify/engine/internal/agentbundle"
	"github.com/threadify/engine/internal/app"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/pkg/processdocs"
	"go.uber.org/zap"
	"threadify-go/shared/logger"
)

// Release builds inject these values through Go linker flags.
var (
	version = "dev"
	commit  = "unknown"
)

const shutdownTimeout = 30 * time.Second

func main() {
	if handled, err := processdocs.RunWorker(os.Args[1:], os.Stdin, os.Stdout); handled {
		if err != nil {
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

type cliOptions struct {
	installRuntime bool
	configPath     string
	mode           string
	showVersion    bool
	healthcheck    bool
	withAgent      bool
	agentCache     string
	agentArchive   string
}

func parseCLIOptions(args []string) (*cliOptions, bool, error) {
	opts := &cliOptions{}
	if len(args) >= 2 && args[0] == "agent" && args[1] == "install-runtime" {
		opts.installRuntime = true
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	flags := flag.NewFlagSet("threadify", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Threadify Engine. Use the separate threadify CLI client for login, rulebooks, profiles and threads.")
		flags.PrintDefaults()
	}
	withAgentDefault := os.Getenv("THREADIFY_WITH_AGENT") == "true" || os.Getenv("THREADIFY_WITH_AGENT") == "1"
	flags.StringVar(&opts.configPath, "config", os.Getenv("CONFIG_PATH"), "Engine configuration file")
	flags.StringVar(&opts.mode, "mode", "", "combined (default), engine, or writer; split modes require external NATS")
	flags.BoolVar(&opts.showVersion, "version", false, "print version and commit, then exit")
	flags.BoolVar(&opts.healthcheck, "healthcheck", false, "check the configured server's health and exit")
	flags.BoolVar(&opts.withAgent, "with-agent", withAgentDefault, "install the pinned runtime if needed and start the bundled Threadify agent")
	flags.StringVar(&opts.agentCache, "agent-cache-dir", os.Getenv("THREADIFY_AGENT_CACHE_DIR"), "persistent agent runtime cache directory")
	flags.StringVar(&opts.agentArchive, "agent-runtime-archive", "", "install the matching runtime from a local archive instead of downloading it")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if flags.NArg() != 0 {
		return nil, false, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return opts, false, nil
}

func run(args []string) error {
	opts, helpShown, err := parseCLIOptions(args)
	if err != nil || helpShown {
		return err
	}
	// Version inspection must work without configuration or external services.
	if opts.showVersion {
		fmt.Printf("threadify %s (%s)\n", version, commit)
		return nil
	}
	if opts.installRuntime {
		return installAgentRuntime(opts)
	}
	cfg, err := loadAndValidateConfig(opts)
	if err != nil {
		return err
	}
	if opts.healthcheck {
		return checkHealth(cfg)
	}
	if err := app.ValidateAgentConfiguration(cfg); err != nil {
		return err
	}
	return runServer(cfg)
}

func installAgentRuntime(opts *cliOptions) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	path, err := agentbundle.InstallRuntime(ctx, agentbundle.Options{Version: version, CacheDir: opts.agentCache, ArchivePath: opts.agentArchive})
	if err != nil {
		return fmt.Errorf("install agent runtime: %w", err)
	}
	fmt.Printf("Threadify agent runtime ready: %s\n", path)
	return nil
}

func loadAndValidateConfig(opts *cliOptions) (*config.Config, error) {
	if opts.agentArchive != "" && !opts.withAgent {
		return nil, errors.New("--agent-runtime-archive requires --with-agent or agent install-runtime")
	}
	cfg, err := app.LoadConfigPath(opts.configPath)
	if err != nil {
		return nil, err
	}
	if opts.mode != "" {
		cfg.RuntimeMode = opts.mode
	}
	cfg.WithAgent, cfg.AgentVersion = opts.withAgent, version
	cfg.AgentCacheDir, cfg.AgentRuntimeArchive = opts.agentCache, opts.agentArchive
	if err := config.ValidateRuntime(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func newHTTPServer(cfg *config.Config, handler http.Handler) *http.Server {
	// Keep HTTP/1 for the dashboard, REST, SSE, and gRPC-Web, and accept native
	// gRPC over HTTP/2 on the same listener. TLS terminates at the ingress;
	// the ingress must use HTTP/2 on its connection to the Engine as well.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Server{
		Addr: net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port)), Handler: handler,
		Protocols: protocols, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
	}
}

func localLoopbackHost(host string) string {
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}

func runServer(cfg *config.Config) error {
	appLogger, err := logger.NewLogger(os.Getenv("GO_ENV") == "production")
	if err != nil {
		return fmt.Errorf("initialize logger: %w", err)
	}
	defer appLogger.Sync() //nolint:errcheck
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	engineApp, err := app.New(ctx, cfg, appLogger)
	if err != nil {
		return fmt.Errorf("initialize app: %w", err)
	}
	srv := newHTTPServer(cfg, engineApp.Handler)
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return errors.Join(err, engineApp.Close(shutdownCtx))
	}
	agentHost, agentPort, _ := net.SplitHostPort(listener.Addr().String())
	engineApp.StartAgent(ctx, "http://"+net.JoinHostPort(localLoopbackHost(agentHost), agentPort))
	return serveUntilShutdown(ctx, srv, listener, engineApp, cfg, appLogger)
}

func serveUntilShutdown(ctx context.Context, srv *http.Server, listener net.Listener, engineApp *app.App, cfg *config.Config, appLogger *zap.Logger) error {
	serveErr := make(chan error, 1)
	go func() {
		appLogger.Info("starting Threadify", zap.String("address", srv.Addr), zap.String("mode", cfg.RuntimeMode), zap.String("broker", cfg.NATS.Mode))
		serveErr <- srv.Serve(listener)
	}()
	var runErr error
	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	engineApp.BeginShutdown()
	appLogger.Info("shutting down")
	// Request cancellation must not cancel persistence's final writes.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		runErr = errors.Join(runErr, err)
		_ = srv.Close()
	}
	runErr = errors.Join(runErr, engineApp.Close(shutdownCtx))
	appLogger.Info("shutdown complete")
	return runErr
}

func checkHealth(cfg *config.Config) error {
	host := localLoopbackHost(cfg.Server.Host)
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Server.Port)) + "/health")
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: HTTP %d", response.StatusCode)
	}
	return nil
}
