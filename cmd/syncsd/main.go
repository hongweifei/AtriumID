// Command syncsd keeps Matrix identities, rooms and power levels aligned with the account server.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/atrium-platform/atrium/internal/federation/matrix"
	syncsvc "github.com/atrium-platform/atrium/internal/federation/sync"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/settings"
)

func main() {
	if err := platform.RunAsService("atrium-syncsd", run); err != nil {
		slog.Error("syncsd terminated", "error", err)
		os.Exit(1)
	}
}

func waitForMarker(ctx context.Context, path string) error {
	logged := false
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if !logged {
			slog.Info("等待配置初始化标记", "marker", path)
			logged = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func run(ctx context.Context) error {
	flags := flag.NewFlagSet("syncsd", flag.ContinueOnError)
	envFile := flags.String("env-file", "", "环境变量文件")
	waitMarker := flags.String("wait-marker", "", "启动前等待该文件出现")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	path := *envFile
	if path == "" {
		path = os.Getenv("ATRIUM_ENV_FILE")
	}
	if path != "" {
		if err := envfile.Apply(path); err != nil {
			return err
		}
	}
	if *waitMarker != "" {
		if err := waitForMarker(ctx, *waitMarker); err != nil {
			return err
		}
	}
	bootstrapConfig, err := config.LoadBootstrap()
	if err != nil {
		return err
	}
	log, closer, err := platform.NewLoggerWithFile(bootstrapConfig.LogLevel, bootstrapConfig.Environment, bootstrapConfig.SyncLogFile)
	if err != nil {
		return err
	}
	if closer != nil {
		defer closer.Close()
	}
	st, err := store.Open(ctx, database.Config{URL: bootstrapConfig.DatabaseURL, AuthToken: bootstrapConfig.DatabaseAuthToken}, log)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}
	snapshot, err := settings.New(st).Initialize(ctx)
	if err != nil {
		return err
	}
	cfg, err := bootstrapConfig.SyncConfig(snapshot)
	if err != nil {
		return err
	}
	client := matrix.New(matrix.Config{
		HomeserverURL:   cfg.Matrix.HomeserverURL,
		ServerName:      cfg.Matrix.ServerName,
		ApplicationID:   cfg.Matrix.ApplicationID,
		ASToken:         cfg.Matrix.ASToken,
		SenderLocalpart: cfg.Matrix.SenderLocalpart,
		UserLocalpart:   cfg.Matrix.UserLocalpart,
		AliasPrefix:     cfg.Matrix.AliasPrefix,
		AdminURL:        cfg.Matrix.AdminURL,
		AdminToken:      cfg.Matrix.AdminToken,
		Timeout:         cfg.Matrix.RequestTimeout,
	})
	service := syncsvc.New(cfg, log, st, client)
	httpServer := &http.Server{
		Addr:              cfg.Matrix.ListenAddr,
		Handler:           service.ASHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- httpServer.ListenAndServe()
	}()
	go service.Run(ctx)
	log.Info("syncsd running", "addr", cfg.Matrix.ListenAddr, "consumer", cfg.Sync.ConsumerName)
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-serverErr:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Error("application service server stopped", "error", serveErr)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return shutdownErr
}
