// Command server runs the Hey Cloud API.
//
//	server             migrate, seed and serve
//	server migrate     apply migrations and exit
//	server seed        apply migrations, seed and exit
//	server backup-key  print the passphrase of the database backups
//	server test-email you@example.com
//	                   send one email with the SMTP settings and exit
//	server test-registrar
//	                   print the deposit at RNA.id and exit
//	server reset-two-step you@example.com
//	                   remove the two-step login of an account that is locked out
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
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/registrar"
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
	case "", "migrate", "seed", "reset-two-step":
	case "test-email":
		return testEmail(ctx, cfg, os.Args[2:])
	case "test-registrar":
		if cfg.RNAAPIKey == "" {
			return errors.New("RNA_API_KEY is empty")
		}
		balance, err := registrar.NewRNA(cfg.RNAResellerID, cfg.RNAAPIKey).Balance(ctx)
		if err == nil {
			slog.Info("RNA.id accepts the key", "deposit", balance)
		}
		return err
	case "backup-key":
		// Works without the database, for when that is lost too.
		key, err := backup.Passphrase(cfg.EncryptionKey)
		if err == nil {
			fmt.Println(key)
		}
		return err
	default:
		return errors.New("unknown command: use migrate, seed, test-email, test-registrar, backup-key, reset-two-step or no argument")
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
	if command == "reset-two-step" {
		return resetTwoStep(ctx, cfg, store, cipher, os.Args[2:])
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

func testEmail(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: server test-email you@example.com")
	}
	if cfg.SMTPHost == "" {
		return errors.New("SMTP_HOST is empty")
	}
	err := app.NewSender(cfg).Send(ctx, fmt.Sprintf("test.%d", time.Now().UnixMilli()), args[0], mail.Message{
		Subject: "Email percobaan Hey Cloud", Lines: []string{"Pengaturan email Hey Cloud sudah benar."}})
	if err == nil {
		slog.Info("email accepted by the mail server", "to", args[0])
	}
	return err
}

func resetTwoStep(ctx context.Context, cfg *config.Config, store *repository.Store, cipher *crypto.Cipher, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: server reset-two-step you@example.com")
	}
	// The running API delivers the email that this queues.
	mailer := &service.Mail{Store: store, Cipher: cipher, Sender: app.NewSender(cfg), WebURL: cfg.WebURL}
	twoStep := &service.TwoStep{Auth: &service.Auth{Store: store}, Cipher: cipher, Mail: mailer}
	if err := twoStep.ResetByEmail(ctx, args[0]); err != nil {
		return err
	}
	slog.Info("two-step login removed: staff sets it up again at the next login", "email", args[0])
	return nil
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
