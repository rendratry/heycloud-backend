package service

import (
	"context"
	"log/slog"
	"slices"
	"strings"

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
	if err := seedAddons(ctx, store); err != nil {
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
	user := &domain.User{Name: cfg.SuperadminName, Email: cfg.SuperadminEmail, PasswordHash: string(hash), Role: domain.RoleSuperadmin, IsActive: true}
	if err := store.CreateUser(ctx, user); err != nil {
		return err
	}
	slog.Info("superadmin created", "user_id", user.ID)
	return nil
}

// seedPackages creates the default catalogue. The prices are placeholders
// until the owner sets them at /admin/packages.
func seedPackages(ctx context.Context, store *repository.Store) error {
	existing, err := store.Packages(ctx, false)
	if err != nil {
		return err
	}
	for _, p := range existing {
		// Databases older than the product catalogue only hold landing_page.
		if p.Product != domain.ProductLandingPage {
			return nil
		}
	}
	err = store.InTx(ctx, func(tx *repository.Store) error {
		ids := map[string]int64{}
		for _, p := range defaultPackages {
			p.PriceYearlyIDR, p.IsActive = p.PriceMonthlyIDR*10, true
			if p.Product == domain.ProductBundle {
				size := strings.TrimPrefix(p.Slug, "lengkap-")
				p.Bundle = &domain.Bundle{LandingPageID: ids["landing-"+size], BackendID: ids["backend-"+size], DatabaseID: ids["database-"+size]}
			}
			if err := tx.CreatePackage(ctx, &p); err != nil {
				return err
			}
			ids[p.Slug] = p.ID
		}
		return nil
	})
	if err == nil {
		slog.Info("default packages created")
	}
	return err
}

var defaultPackages = []domain.Package{
	{
		Product: domain.ProductLandingPage, Slug: "landing-kecil", Name: "Landing Page Kecil", NameEN: "Small Landing Page", PriceMonthlyIDR: 49_000, TargetNodeTag: "umkm-shared",
		Description:   "Halaman pertama untuk usaha kecil, langsung online tanpa urusan teknis.",
		DescriptionEN: "A first page for a small business, online right away with no technical work.",
		Features:      domain.PackageFeatures{StorageGB: 1, RAMMB: 128, CPU: 0.25, Items: []string{"Semua template halaman", "Subdomain heycloud.id atau domain sendiri", "SSL gratis", "Dukungan WhatsApp"}, ItemsEN: []string{"All page templates", "heycloud.id subdomain or your own domain", "Free SSL", "WhatsApp support"}},
	},
	{
		Product: domain.ProductLandingPage, Slug: "landing-sedang", Name: "Landing Page Sedang", NameEN: "Medium Landing Page", PriceMonthlyIDR: 99_000, TargetNodeTag: "umkm-shared",
		Description:   "Untuk usaha yang rutin beriklan dan menerima pengunjung setiap hari.",
		DescriptionEN: "For businesses that advertise regularly and get visitors every day.",
		Features:      domain.PackageFeatures{StorageGB: 1, RAMMB: 256, CPU: 0.5, Items: []string{"Semua template halaman", "Subdomain heycloud.id atau domain sendiri", "SSL gratis", "Dukungan WhatsApp", "Kapasitas 2 kali ukuran Kecil"}, ItemsEN: []string{"All page templates", "heycloud.id subdomain or your own domain", "Free SSL", "WhatsApp support", "2 times the capacity of Small"}},
	},
	{
		Product: domain.ProductLandingPage, Slug: "landing-besar", Name: "Landing Page Besar", NameEN: "Large Landing Page", PriceMonthlyIDR: 199_000, TargetNodeTag: "umkm-shared",
		Description:   "Untuk promo dan katalog dengan lonjakan pengunjung.",
		DescriptionEN: "For promotions and catalogues with peaks in visitors.",
		Features:      domain.PackageFeatures{StorageGB: 1, RAMMB: 512, CPU: 1, Items: []string{"Semua template halaman", "Subdomain heycloud.id atau domain sendiri", "SSL gratis", "Dukungan WhatsApp", "Kapasitas 4 kali ukuran Kecil"}, ItemsEN: []string{"All page templates", "heycloud.id subdomain or your own domain", "Free SSL", "WhatsApp support", "4 times the capacity of Small"}},
	},
	{
		Product: domain.ProductBackend, Slug: "backend-kecil", Name: "Backend Kecil", NameEN: "Small Backend", PriceMonthlyIDR: 79_000, TargetNodeTag: "high-cpu",
		Description:   "Untuk API sederhana, bot, atau aplikasi internal.",
		DescriptionEN: "For simple APIs, bots or internal apps.",
		Features:      domain.PackageFeatures{StorageGB: 1, RAMMB: 512, CPU: 0.5, Items: []string{"RAM 512 MB dan 0,5 vCPU", "Dari image Docker atau repositori Git", "SSL gratis", "Dukungan WhatsApp"}, ItemsEN: []string{"512 MB RAM and 0.5 vCPU", "From a Docker image or Git repository", "Free SSL", "WhatsApp support"}},
	},
	{
		Product: domain.ProductBackend, Slug: "backend-sedang", Name: "Backend Sedang", NameEN: "Medium Backend", PriceMonthlyIDR: 149_000, TargetNodeTag: "high-cpu",
		Description:   "Untuk aplikasi yang dipakai pelanggan setiap hari.",
		DescriptionEN: "For apps your customers use every day.",
		Features:      domain.PackageFeatures{StorageGB: 5, RAMMB: 1024, CPU: 1, Items: []string{"RAM 1 GB dan 1 vCPU", "Dari image Docker atau repositori Git", "SSL gratis", "Dukungan WhatsApp"}, ItemsEN: []string{"1 GB RAM and 1 vCPU", "From a Docker image or Git repository", "Free SSL", "WhatsApp support"}},
	},
	{
		Product: domain.ProductBackend, Slug: "backend-besar", Name: "Backend Besar", NameEN: "Large Backend", PriceMonthlyIDR: 299_000, TargetNodeTag: "high-cpu",
		Description:   "Untuk aplikasi dengan banyak pengguna atau proses berat.",
		DescriptionEN: "For apps with many users or heavy processing.",
		Features:      domain.PackageFeatures{StorageGB: 20, RAMMB: 2048, CPU: 2, Items: []string{"RAM 2 GB dan 2 vCPU", "Dari image Docker atau repositori Git", "SSL gratis", "Dukungan WhatsApp"}, ItemsEN: []string{"2 GB RAM and 2 vCPU", "From a Docker image or Git repository", "Free SSL", "WhatsApp support"}},
	},
	{
		Product: domain.ProductDatabase, Slug: "database-kecil", Name: "Database Kecil", NameEN: "Small Database", PriceMonthlyIDR: 49_000,
		Description:   "Cukup untuk data pelanggan dan pesanan usaha kecil.",
		DescriptionEN: "Enough for the customer and order data of a small business.",
		Features:      domain.PackageFeatures{StorageGB: 1, RAMMB: 512, CPU: 0.5, Items: []string{"MySQL, MariaDB, PostgreSQL, atau Valkey (Redis)", "Penyimpanan 1 GB", "RAM 512 MB"}, ItemsEN: []string{"MySQL, MariaDB, PostgreSQL or Valkey (Redis)", "1 GB storage", "512 MB RAM"}},
	},
	{
		Product: domain.ProductDatabase, Slug: "database-sedang", Name: "Database Sedang", NameEN: "Medium Database", PriceMonthlyIDR: 99_000,
		Description:   "Untuk toko online atau aplikasi dengan data yang terus bertambah.",
		DescriptionEN: "For online shops or apps whose data keeps growing.",
		Features:      domain.PackageFeatures{StorageGB: 5, RAMMB: 1024, CPU: 1, Items: []string{"MySQL, MariaDB, PostgreSQL, atau Valkey (Redis)", "Penyimpanan 5 GB", "RAM 1 GB"}, ItemsEN: []string{"MySQL, MariaDB, PostgreSQL or Valkey (Redis)", "5 GB storage", "1 GB RAM"}},
	},
	{
		Product: domain.ProductDatabase, Slug: "database-besar", Name: "Database Besar", NameEN: "Large Database", PriceMonthlyIDR: 199_000,
		Description:   "Untuk data besar dan laporan yang berat.",
		DescriptionEN: "For large data and heavy reports.",
		Features:      domain.PackageFeatures{StorageGB: 20, RAMMB: 2048, CPU: 2, Items: []string{"MySQL, MariaDB, PostgreSQL, atau Valkey (Redis)", "Penyimpanan 20 GB", "RAM 2 GB"}, ItemsEN: []string{"MySQL, MariaDB, PostgreSQL or Valkey (Redis)", "20 GB storage", "2 GB RAM"}},
	},
	{
		Product: domain.ProductBundle, Slug: "lengkap-kecil", Name: "Paket Lengkap Kecil", NameEN: "Small Complete Package", PriceMonthlyIDR: 149_000,
		Description:   "Landing page, backend, dan database untuk memulai.",
		DescriptionEN: "Landing page, backend and database to get started.",
		Features:      domain.PackageFeatures{Items: []string{}},
	},
	{
		Product: domain.ProductBundle, Slug: "lengkap-sedang", Name: "Paket Lengkap Sedang", NameEN: "Medium Complete Package", PriceMonthlyIDR: 299_000,
		Description:   "Ketiganya dengan ukuran untuk bisnis yang sudah berjalan.",
		DescriptionEN: "All three, sized for a business that is up and running.",
		Features:      domain.PackageFeatures{Items: []string{}},
	},
	{
		Product: domain.ProductBundle, Slug: "lengkap-besar", Name: "Paket Lengkap Besar", NameEN: "Large Complete Package", PriceMonthlyIDR: 599_000,
		Description:   "Ketiganya dengan ukuran terbesar.",
		DescriptionEN: "All three in the largest size.",
		Features:      domain.PackageFeatures{Items: []string{}},
	},
}

// seedAddons creates one size of each kind. The price of the storage is a
// placeholder, like those of the packages.
func seedAddons(ctx context.Context, store *repository.Store) error {
	existing, err := store.Addons(ctx, "", false)
	if err != nil {
		return err
	}
	for _, a := range []domain.Addon{
		{Kind: domain.AddonStorage, Amount: 10, PriceMonthlyIDR: 20_000, PriceYearlyIDR: 200_000, IsActive: true},
		{Kind: domain.AddonBackup, Amount: 7, PriceMonthlyIDR: 5_000, PriceYearlyIDR: 50_000, IsActive: true},
	} {
		if slices.ContainsFunc(existing, func(e domain.Addon) bool { return e.Kind == a.Kind }) {
			continue
		}
		if err := store.CreateAddon(ctx, &a); err != nil {
			return err
		}
	}
	return nil
}

func seedSiteTemplates(ctx context.Context, store *repository.Store) error {
	existing, err := store.SiteTemplates(ctx, false)
	if err != nil {
		return err
	}
	builtin, err := sitepage.Builtin()
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return replaceRetiredCafe(ctx, store, existing, builtin[2])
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

// replaceRetiredCafe gives an untouched copy of the old café template the new
// design. Its fields stay, so content that clients filled in keeps working.
func replaceRetiredCafe(ctx context.Context, store *repository.Store, existing []repository.SiteTemplateRow, cafe domain.SiteTemplate) error {
	for _, row := range existing {
		t, err := store.SiteTemplateByID(ctx, row.ID)
		if err != nil {
			return err
		}
		if !sitepage.IsRetired(t.HTML) {
			continue
		}
		t.HTML = cafe.HTML
		if t.SampleName == "Warung Kopi Pojok" {
			t.SampleName, t.Sample = cafe.SampleName, cafe.Sample
		}
		if err := sitepage.Validate(&t); err != nil {
			// The fields were edited, so the new page does not fit them.
			slog.Warn("the old café template was kept", "template_id", t.ID, "error", err)
			continue
		}
		if err := store.UpdateSiteTemplate(ctx, &t); err != nil {
			return err
		}
		slog.Info("café template redesigned", "template_id", t.ID)
	}
	return nil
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
		n.SetupStatus, n.IsPrepared = domain.SetupReady, true
		if err := store.CreateNode(ctx, &n); err != nil {
			return err
		}
	}
	slog.Info("sample mock nodes created")
	return nil
}
