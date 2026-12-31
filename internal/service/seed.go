package service

import (
	"context"
	"log/slog"

	"golang.org/x/crypto/bcrypt"

	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/sitepage"
)

// Seed is safe to run on every startup: each group is only created while its
// table has no matching rows, so later edits are never overwritten.
func Seed(ctx context.Context, cfg *config.Config, store *repository.Store, cipher *crypto.Cipher) error {
	if err := seedSuperadmin(ctx, cfg, store); err != nil {
		return err
	}
	if err := seedPackages(ctx, store); err != nil {
		return err
	}
	if err := seedSiteTemplates(ctx, store); err != nil {
		return err
	}
	// Sample nodes have fake addresses, so they only exist in mock mode.
	if cfg.OrchestratorMode == config.ModeMock {
		return seedMockNodes(ctx, store, cipher)
	}
	return nil
}

func seedSuperadmin(ctx context.Context, cfg *config.Config, store *repository.Store) error {
	exists, err := store.HasSuperadmin(ctx)
	if err != nil || exists {
		return err
	}
	if cfg.SuperadminEmail == "" {
		slog.Warn("no superadmin exists; set SUPERADMIN_EMAIL and SUPERADMIN_PASSWORD to create one")
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(cfg.SuperadminPassword), bcryptCost)
	if err != nil {
		return err
	}
	user := &domain.User{Name: cfg.SuperadminName, Email: cfg.SuperadminEmail, PasswordHash: string(hash), Role: domain.RoleSuperadmin}
	if err := store.CreateUser(ctx, user); err != nil {
		return err
	}
	slog.Info("superadmin created", "user_id", user.ID)
	return nil
}

func seedPackages(ctx context.Context, store *repository.Store) error {
	existing, err := store.Packages(ctx, false)
	if err != nil || len(existing) > 0 {
		return err
	}
	for _, p := range []domain.Package{
		{
			Slug: "umkm-starter", Name: "UMKM Starter",
			Description:     "Website pertama untuk usaha kecil, langsung online tanpa urusan teknis.",
			PriceMonthlyIDR: 49_000, PriceYearlyIDR: 490_000, TargetNodeTag: "umkm-shared",
			Features: domain.PackageFeatures{StorageGB: 5, RAMMB: 256, CPU: 0.5, Items: []string{
				"Penyimpanan SSD 5 GB", "Subdomain heycloud.id atau domain sendiri", "SSL gratis", "Dukungan WhatsApp jam kerja",
			}},
		},
		{
			Slug: "bisnis-pro", Name: "Bisnis Pro",
			Description:     "Untuk bisnis yang sudah punya domain sendiri dan pengunjung rutin setiap hari.",
			PriceMonthlyIDR: 149_000, PriceYearlyIDR: 1_490_000, TargetNodeTag: "umkm-shared",
			Features: domain.PackageFeatures{StorageGB: 25, RAMMB: 1024, CPU: 1, Items: []string{
				"Penyimpanan SSD 25 GB", "RAM 1 GB dan 1 vCPU", "SSL gratis", "Dukungan WhatsApp prioritas",
			}},
		},
		{
			Slug: "cloud-dedicated", Name: "Cloud Dedicated",
			Description:     "Sumber daya lebih besar untuk aplikasi Docker dan toko online yang ramai.",
			PriceMonthlyIDR: 499_000, PriceYearlyIDR: 4_990_000, TargetNodeTag: "high-cpu",
			Features: domain.PackageFeatures{StorageGB: 100, RAMMB: 4096, CPU: 2, Items: []string{
				"Penyimpanan SSD 100 GB", "RAM 4 GB dan 2 vCPU", "Cocok untuk aplikasi Docker", "SSL gratis", "Dukungan WhatsApp prioritas",
			}},
		},
	} {
		p.IsActive = true
		if err := store.CreatePackage(ctx, &p); err != nil {
			return err
		}
	}
	slog.Info("default packages created")
	return nil
}

func seedSiteTemplates(ctx context.Context, store *repository.Store) error {
	existing, err := store.SiteTemplates(ctx, false)
	if err != nil || len(existing) > 0 {
		return err
	}
	builtin, err := sitepage.Builtin()
	if err != nil {
		return err
	}
	err = store.InTx(ctx, func(tx *repository.Store) error {
		for i := range builtin {
			if err := tx.CreateSiteTemplate(ctx, &builtin[i]); err != nil {
				return err
			}
		}
		return tx.AdoptLegacyPages(ctx, builtin[0].ID, builtin[1].ID)
	})
	if err == nil {
		slog.Info("default site templates created")
	}
	return err
}

func seedMockNodes(ctx context.Context, store *repository.Store, cipher *crypto.Cipher) error {
	existing, err := store.Nodes(ctx)
	if err != nil || len(existing) > 0 {
		return err
	}
	credential, err := cipher.Encrypt("mock-credential")
	if err != nil {
		return err
	}
	// 203.0.113.0/24 is reserved for documentation, so nothing can be reached by mistake.
	for _, n := range []domain.Node{
		{Name: "jkt-shared-01", Provider: "Biznet", Region: "Jakarta", IPAddress: "203.0.113.10", MaxDeployments: 50,
			CPUCores: 4, RAMMB: 8192, DiskGB: 160, Tags: domain.StringList{"umkm-shared", "id-local"}},
		{Name: "sgp-compute-01", Provider: "DigitalOcean", Region: "Singapore", IPAddress: "203.0.113.20", MaxDeployments: 10,
			CPUCores: 8, RAMMB: 16384, DiskGB: 320, Tags: domain.StringList{"high-cpu"}},
	} {
		n.SSHPort, n.SSHUser, n.AuthType = 22, "root", domain.AuthPassword
		n.EncryptedCredential, n.Status = credential, domain.NodeActive
		if err := store.CreateNode(ctx, &n); err != nil {
			return err
		}
	}
	slog.Info("sample mock nodes created")
	return nil
}
