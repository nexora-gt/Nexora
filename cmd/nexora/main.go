package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/httpapi"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/relay"
	"nexora.dev/nexora/internal/sshgit"
	"nexora.dev/nexora/internal/storage"
	"nexora.dev/nexora/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("nexora exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	var configPath string
	var showVersion bool
	var rotateMasterKey bool
	var registerRelay bool
	flag.StringVar(&configPath, "config", "", "path to a JSON configuration file")
	flag.BoolVar(&showVersion, "version", false, "print version and exit")
	flag.BoolVar(&rotateMasterKey, "rotate-master-key", false, "re-encrypt stored keys with a new master key and exit (stop the service first)")
	flag.BoolVar(&registerRelay, "register-relay", false, "register this instance with relay_url and save the relay token, then exit")
	flag.Parse()

	if showVersion {
		fmt.Println("nexora " + httpapi.Version)
		return nil
	}

	if registerRelay {
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		if cfg.RelayURL == "" {
			return errors.New("relay_url must be configured before registering with a relay")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		reg, err := relay.Register(ctx, cfg.RelayURL, cfg.ExternalOrigin(), cfg.InstanceName, cfg.RelayRegistrationToken)
		if err != nil {
			return fmt.Errorf("register with relay: %w", err)
		}
		if err := relay.WriteTokenFile(cfg.RelayTokenFile, reg.Token); err != nil {
			return fmt.Errorf("save relay token: %w", err)
		}
		fmt.Printf("Registered %s with relay %s.\nRelay token saved to %s (mode 0600).\nRestart Nexora to enable relay federation.\n", cfg.ExternalOrigin(), cfg.RelayURL, cfg.RelayTokenFile)
		return nil
	}

	if rotateMasterKey {
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		db, err := storage.Open(ctx, cfg.DatabaseURL)
		if err != nil {
			return fmt.Errorf("connect database: %w", err)
		}
		defer db.Close()
		backupPath, err := identity.RotateMasterKeyFile(ctx, db, cfg.MasterKeyFile)
		if err != nil {
			return fmt.Errorf("rotate master key: %w", err)
		}
		fmt.Printf("Master key rotated. Old key backup: %s\nRestart the service to use the new key.\n", backupPath)
		return nil
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	if err := cfg.EnsureDataDirs(); err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	keyring, err := identity.LoadOrCreateKeyring(cfg.MasterKeyFile)
	if err != nil {
		return fmt.Errorf("load master key: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	db, err := storage.Open(startupCtx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer db.Close()
	if err := db.Migrate(startupCtx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	api, err := httpapi.NewWithKeyring(cfg, db, keyring, web.FS(), logger)
	if err != nil {
		return fmt.Errorf("initialize server: %w", err)
	}
	defer api.Close()

	sshServer, err := sshgit.New(cfg, db, logger)
	if err != nil {
		return fmt.Errorf("initialize SSH server: %w", err)
	}
	if _, err := sshServer.Start(ctx); err != nil {
		return err
	}
	defer sshServer.Close()

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("nexora listening",
			"addr", cfg.ListenAddr,
			"origin", cfg.ExternalOrigin(),
			"instance", cfg.InstanceName,
			"version", httpapi.Version,
		)
		errCh <- httpServer.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer shutdownCancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown server: %w", err)
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve: %w", err)
	}
}
