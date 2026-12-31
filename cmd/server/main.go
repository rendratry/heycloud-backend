// Command server runs the Hey Cloud API.
//
//	server             migrate, seed and serve
//	server migrate     apply migrations and exit
//	server seed        apply migrations, seed and exit
//	server backup-key  print the passphrase of the database backups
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

	"github.com/joho/godotenv"

	"github.com/rendratry/heycloud-backend/internal/app"
	"github.com/rendratry/heycloud-backend/internal/backup"
	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
	"github.com/rendratry/heycloud-backend/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	// Real environment variables win over .env, which is optional.
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	command := ""
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	switch command {
	case "", "migrate", "seed":
	case "backup-key":
		// Works without the database, for when that is lost too.
		key, err := backup.Passphrase(cfg.EncryptionKey)
		if err == nil {
			fmt.Println(key)
		}
		return err
	default:
		return errors.New("unknown command: use migrate, seed, backup-key or no argument")
	}

	store, err := repository.Open(ctx, cfg.DBDSN)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := repository.Migrate(cfg.DBDSN, migrations.FS); err != nil {
		return err
	}
	if command == "migrate" {
		return nil
	}
	cipher, err := crypto.New(cfg.EncryptionKey)
	if err != nil {
		return err
	}
	if err := service.Seed(ctx, cfg, store, cipher); err != nil {
		return err
	}
	if command == "seed" {
		return nil
	}

	application, err := app.New(cfg, store, cipher)
	if err != nil {
		return err
	}
	if err := application.Start(ctx); err != nil {
		return err
	}
	// The deferred stop runs first, so workers finish before the pool closes.
	defer application.Wait()
	defer stop()
	return serve(ctx, &http.Server{Addr: cfg.HTTPAddr, Handler: application.Handler,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute})
}

func serve(ctx context.Context, srv *http.Server) error {
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("listening", "addr", srv.Addr)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}
