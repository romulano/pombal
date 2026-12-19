package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"pombal/internal/api"
	"pombal/internal/config"
	"pombal/internal/provider"
	"pombal/internal/providers/dropmail"
	"pombal/internal/providers/guerrilla"
	"pombal/internal/providers/maildrop"
	"pombal/internal/providers/mailtm"
	"pombal/internal/service"
	"pombal/internal/store"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pombal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var st store.Store
	switch cfg.Store {
	case "postgres":
		pg, err := store.NewPostgres(ctx, cfg.DatabaseURL)
		if err != nil {
			return err
		}
		st = pg
	case "memory":
		log.Warn("using in-memory store: inboxes are lost on restart")
		st = store.NewMemory()
	default:
		return fmt.Errorf("unknown POMBAL_STORE %q", cfg.Store)
	}
	defer st.Close()

	reg, err := buildRegistry(cfg, st)
	if err != nil {
		return err
	}
	if cfg.APIKey == "" {
		log.Warn("POMBAL_API_KEY is empty: the API is open to anyone who can reach it")
	}

	svc := service.New(reg, st, service.Config{
		PollInterval:     cfg.PollInterval,
		BreakerThreshold: cfg.BreakerThreshold,
		BreakerCooldown:  cfg.BreakerCooldown,
	}, log)
	go svc.RunJanitor(ctx, 15*time.Minute)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.New(svc, st, cfg.APIKey, cfg.MaxWait, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: /wait and /stream are long-lived by design.
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("pombal api listening", "version", version, "addr", cfg.Addr, "providers", reg.Names(), "store", cfg.Store)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func buildRegistry(cfg config.Config, st store.Store) (*provider.Registry, error) {
	reg := provider.NewRegistry()
	for _, name := range cfg.Providers {
		switch name {
		case mailtm.Name:
			reg.Register(mailtm.New(cfg.MailtmBaseURL, nil))
		case maildrop.Name:
			reg.Register(maildrop.New(cfg.MaildropEndpoint, nil))
		case dropmail.Name:
			reg.Register(dropmail.New(dropmail.Options{BaseURL: cfg.DropmailBaseURL, Token: cfg.DropmailToken, Settings: st}))
		case guerrilla.Name:
			reg.Register(guerrilla.New(cfg.GuerrillaURL, nil))
		default:
			return nil, fmt.Errorf("unknown provider %q in POMBAL_PROVIDERS", name)
		}
	}
	return reg, nil
}

// healthcheck lets the distroless image (no curl/wget) report container health.
func healthcheck() int {
	addr := os.Getenv("POMBAL_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if addr[0] == ':' {
		addr = "127.0.0.1" + addr
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + addr + "/readyz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}
