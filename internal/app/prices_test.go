package app

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/migrations"
)

// useTestCatalogue gives the packages the first prices and sizes of the shop, so
// that the other tests do not depend on what it charges today. It returns the
// packages as they were.
func useTestCatalogue(ctx context.Context, store *repository.Store) ([]domain.Package, error) {
	sold, err := store.Packages(ctx, false)
	if err != nil {
		return nil, err
	}
	prices := map[string]int64{"landing-kecil": 49_000, "landing-sedang": 99_000, "landing-besar": 199_000,
		"backend-kecil": 79_000, "backend-sedang": 149_000, "backend-besar": 299_000,
		"database-kecil": 49_000, "database-sedang": 99_000, "database-besar": 199_000,
		"lengkap-kecil": 149_000, "lengkap-sedang": 299_000, "lengkap-besar": 599_000}
	for _, p := range sold {
		p.PriceMonthlyIDR, p.PriceYearlyIDR = prices[p.Slug], prices[p.Slug]*10
		switch p.Slug {
		case "backend-kecil":
			p.Features.RAMMB, p.Features.CPU = 512, 0.5
			p.Features.Items = append([]string{"RAM 512 MB dan 0,5 vCPU"}, p.Features.Items[1:]...)
			p.Features.ItemsEN = append([]string{"512 MB RAM and 0.5 vCPU"}, p.Features.ItemsEN[1:]...)
			fallthrough
		case "landing-kecil", "database-kecil":
			p.Features.StorageGB = 1
		}
		if err := store.UpdatePackage(ctx, &p); err != nil {
			return nil, err
		}
	}
	return sold, nil
}

func (e *env) migrate(name string) {
	e.t.Helper()
	script, err := migrations.FS.ReadFile(name + ".sql")
	if err != nil {
		e.t.Fatal(err)
	}
	for part := range strings.SplitSeq(string(script), ";\n") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		if _, err := e.raw(part); err != nil {
			e.t.Fatalf("%s: %v: %s", name, err, part)
		}
	}
}

// TestLowerPrices upgrades a shop with the first prices, and sells from it.
func TestLowerPrices(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, old := client.place(alone("lama", "mysql"))
	client.pay(old)
	admin.awaitStatus(ids[0], "active")
	// The price of one package was changed by hand.
	e.backdate(`UPDATE packages SET price_monthly_idr = 88000 WHERE slug = 'backend-besar'`)

	e.migrate("000037_lower_prices.up")
	now, err := e.store.Packages(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	bySlug := map[string]domain.Package{}
	for _, p := range now {
		bySlug[p.Slug] = p
	}
	for _, want := range e.sold {
		if want.Slug == "backend-besar" {
			want.PriceMonthlyIDR, want.PriceYearlyIDR = 88_000, 2_990_000
		}
		if got := bySlug[want.Slug]; !reflect.DeepEqual(got, want) {
			t.Errorf("an old shop must sell the same as a new one:\n got %+v\nwant %+v", got, want)
		}
	}
	for slug, price := range map[string]int64{"database-kecil": 10_000, "database-besar": 100_000, "lengkap-kecil": 25_000, "lengkap-sedang": 125_000, "lengkap-besar": 250_000} {
		if p := bySlug[slug]; p.PriceMonthlyIDR != price || p.PriceYearlyIDR != price*10 {
			t.Errorf("unexpected price %+v", p)
		}
	}

	limit := func(id int) int {
		return num(client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil)["database"].(object)["limit_mb"])
	}
	if got := limit(ids[0]); got != 1024 {
		t.Errorf("a database keeps the storage it was sold with, got %d MB", got)
	}
	small, inv := client.place(alone("baru", "postgresql"))
	client.pay(inv)
	admin.awaitStatus(small[0], "active")
	if got := limit(small[0]); got != 100 {
		t.Errorf("got %d MB", got)
	}
	if got := e.exec.lastSite().Database.LimitMB; got != 100 {
		t.Errorf("the server got %d MB", got)
	}

	// Sizes below 1 GB can be set in the console, down to 100 MB.
	set := func(status int, gb float64) {
		t.Helper()
		admin.want(status, "PUT", "/admin/packages/7", object{"product": "database", "slug": "database-kecil", "name": "Database Kecil", "price_monthly_idr": 10_000,
			"price_yearly_idr": 100_000, "is_active": true, "features": object{"storage_gb": gb, "ram_mb": 512, "cpu": 0.5, "items": []string{}}})
	}
	set(200, 0.25)
	if got := limit(small[0]); got != 250 {
		t.Errorf("got %d MB", got)
	}
	set(200, 0.1)
	if got := limit(small[0]); got != 250 {
		t.Errorf("less storage must not touch existing databases, got %d MB", got)
	}
	set(422, 0.05)

	e.migrate("000037_lower_prices.down")
	if p, err := e.store.PackageByID(t.Context(), 7); err != nil || p.Features.StorageGB != 1 {
		t.Errorf("got %+v: %v", p, err)
	}
}
