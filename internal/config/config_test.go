package config

import (
	"strings"
	"testing"
)

func setValid(t *testing.T) {
	for k, v := range map[string]string{"DB_DSN": "x", "JWT_SECRET": strings.Repeat("a", 32), "ENCRYPTION_MASTER_KEY": strings.Repeat("ab", 32),
		"APP_ENV": "development", "ORCHESTRATOR_MODE": "mock", "IPAYMU_VA": "", "IPAYMU_API_KEY": "", "CLOUDFLARE_API_TOKEN": "", "CLOUDFLARE_ZONE_ID": "", "SUPERADMIN_EMAIL": "", "SUPERADMIN_PASSWORD": ""} {
		t.Setenv(k, v)
	}
}

func TestLoad(t *testing.T) {
	setValid(t)
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_ENV", "production")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "IPAYMU_VA") || !strings.Contains(err.Error(), "ORCHESTRATOR_MODE=mock") {
		t.Fatalf("production must refuse mocks, got %v", err)
	}
}

func TestLoadRejectsWeakSecrets(t *testing.T) {
	setValid(t)
	t.Setenv("JWT_SECRET", "short")
	t.Setenv("ENCRYPTION_MASTER_KEY", "short")
	t.Setenv("CORS_ALLOWED_ORIGINS", "*")
	_, err := Load()
	for _, want := range []string{"JWT_SECRET", "ENCRYPTION_MASTER_KEY", "CORS_ALLOWED_ORIGINS"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("expected a problem with %s, got %v", want, err)
		}
	}
}

func TestLoadCloudflare(t *testing.T) {
	setValid(t)
	t.Setenv("CLOUDFLARE_API_TOKEN", "token")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "set together") || !strings.Contains(err.Error(), "ORCHESTRATOR_MODE=live") {
		t.Fatalf("half a configuration must be refused, got %v", err)
	}
	t.Setenv("CLOUDFLARE_ZONE_ID", strings.Repeat("ab", 16))
	t.Setenv("ORCHESTRATOR_MODE", "live")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}
