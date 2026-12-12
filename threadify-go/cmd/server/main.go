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

func run(args []string) error {
	installRuntime := len(args) >= 2 && args[0] == "agent" && args[1] == "install-runtime"
	if installRuntime {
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
	configPath := flags.String("config", os.Getenv("CONFIG_PATH"), "Engine configuration file")
	mode := flags.String("mode", "", "combined (default), engine, or writer; split modes require external NATS")
	showVersion := flags.Bool("version", false, "print version and commit, then exit")
	healthcheck := flags.Bool("healthcheck", false, "check the configured server's health and exit")
	withAgentDefault := os.Getenv("THREADIFY_WITH_AGENT") == "true" || os.Getenv("THREADIFY_WITH_AGENT") == "1"
	withAgent := flags.Bool("with-agent", withAgentDefault, "install the pinned runtime if needed and start the bundled Threadify agent")
	agentCache := flags.String("agent-cache-dir", os.Getenv("THREADIFY_AGENT_CACHE_DIR"), "persistent agent runtime cache directory")
	agentArchive := flags.String("agent-runtime-archive", "", "install the matching runtime from a local archive instead of downloading it")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	// Version inspection must work without configuration or external services.
	if *showVersion {
		fmt.Printf("threadify %s (%s)\n", version, commit)
		return nil
	}
	if installRuntime {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		path, err := agentbundle.InstallRuntime(ctx, agentbundle.Options{Version: version, CacheDir: *agentCache, ArchivePath: *agentArchive})
		if err != nil {
			return fmt.Errorf("install agent runtime: %w", err)
		}
		fmt.Printf("Threadify agent runtime ready: %s\n", path)
		return nil
	}
	if *agentArchive != "" && !*withAgent {
		return errors.New("--agent-runtime-archive requires --with-agent or agent install-runtime")
	}
	cfg, err := app.LoadConfigPath(*configPath)
	if err != nil {
		return err
	}
	if *mode != "" {
		cfg.RuntimeMode = *mode
	}
	cfg.WithAgent, cfg.AgentVersion = *withAgent, version
	cfg.AgentCacheDir, cfg.AgentRuntimeArchive = *agentCache, *agentArchive
	if err := config.ValidateRuntime(cfg); err != nil {
		return err
	}
	if *healthcheck {
		return checkHealth(cfg)
	}
	if err := app.ValidateAgentConfiguration(cfg); err != nil {
		return err
	}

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
	// Keep HTTP/1 for the dashboard and legacy WebSockets, and accept native
	// gRPC over HTTP/2 on the same listener. TLS terminates at the ingress;
	// the ingress must use HTTP/2 on its connection to the Engine as well.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Addr: net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port)), Handler: engineApp.Handler,
		Protocols: protocols, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
	}
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return errors.Join(err, engineApp.Close(shutdownCtx))
	}
	agentHost, agentPort, _ := net.SplitHostPort(listener.Addr().String())
	if agentHost == "" || agentHost == "0.0.0.0" || agentHost == "::" {
		agentHost = "127.0.0.1"
	}
	engineApp.StartAgent(ctx, "http://"+net.JoinHostPort(agentHost, agentPort))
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
	host := cfg.Server.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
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
