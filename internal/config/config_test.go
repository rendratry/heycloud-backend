package config

import (
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func setValid(t *testing.T) {
	for k, v := range map[string]string{"DB_DSN": "x", "DB_HOST": "", "DB_PORT": "", "DB_NAME": "", "DB_USER": "", "DB_PASSWORD": "", "JWT_SECRET": strings.Repeat("a", 32), "ENCRYPTION_MASTER_KEY": strings.Repeat("ab", 32),
		"PORT": "", "API_URL": "", "APP_ENV": "development", "ORCHESTRATOR_MODE": "mock", "IPAYMU_VA": "", "IPAYMU_API_KEY": "", "CLOUDFLARE_API_TOKEN": "", "CLOUDFLARE_ZONE_ID": "", "RNA_RESELLER_ID": "", "RNA_API_KEY": "", "SUPERADMIN_EMAIL": "", "SUPERADMIN_PASSWORD": "",
		"GOOGLE_CLIENT_ID": "", "GOOGLE_CLIENT_SECRET": "", "GOOGLE_REDIRECT_URL": "", "BACKUP_S3_ENDPOINT": "", "BACKUP_S3_REGION": "",
		"BACKUP_S3_BUCKET": "", "BACKUP_S3_ACCESS_KEY_ID": "", "BACKUP_S3_SECRET_ACCESS_KEY": "", "BACKUP_RETENTION_DAYS": ""} {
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
	if err == nil || !strings.Contains(err.Error(), "ORCHESTRATOR_MODE=mock") {
		t.Fatalf("production must refuse mocks, got %v", err)
	}
}

func TestLoadProduction(t *testing.T) {
	setValid(t)
	for k, v := range map[string]string{"APP_ENV": "production", "ORCHESTRATOR_MODE": "live", "WEB_URL": "https://heycloud.id", "API_URL": "https://api.heycloud.id", "IPAYMU_ENV": "production",
		"IPAYMU_VA": "1", "IPAYMU_API_KEY": "key", "IPAYMU_CALLBACK_URL": "https://api.heycloud.id/api/v1/webhooks/ipaymu", "CORS_ALLOWED_ORIGINS": ""} {
		t.Setenv(k, v)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range c.AllowedOrigins {
		if !strings.HasPrefix(origin, "https://") {
			t.Errorf("%s must not be trusted in production", origin)
		}
	}
	for _, bad := range []struct{ key, value, problem string }{
		{"IPAYMU_ENV", "sandbox", "IPAYMU_ENV must be production"},
		{"CORS_ALLOWED_ORIGINS", "http://localhost:3000", "must start with https://"},
		{"WEB_URL", "http://heycloud.id", "WEB_URL must start"},
		{"APP_ENV", "", "APP_ENV must be staging or production"},
	} {
		t.Run(bad.key, func(t *testing.T) {
			t.Setenv(bad.key, bad.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), bad.problem) {
				t.Errorf("got %v", err)
			}
		})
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

func TestLoadGoogle(t *testing.T) {
	setValid(t)
	t.Setenv("GOOGLE_CLIENT_ID", "id")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_SECRET") {
		t.Errorf("half a credential must be refused, got %v", err)
	}
	t.Setenv("GOOGLE_CLIENT_SECRET", "secret")
	if _, err := Load(); err != nil {
		t.Error(err)
	}
	t.Setenv("GOOGLE_REDIRECT_URL", "https://api.heycloud.id/callback")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "GOOGLE_REDIRECT_URL") {
		t.Errorf("a wrong callback path must be refused, got %v", err)
	}
	t.Setenv("GOOGLE_REDIRECT_URL", "")
	t.Setenv("APP_ENV", "staging")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("plain http must be refused outside development, got %v", err)
	}
}

func TestLoadPayments(t *testing.T) {
	setValid(t)
	for _, c := range []struct {
		env, va, key string
		ipaymu, mock bool
	}{
		{"development", "", "", false, true},
		{"development", "1", "key", true, false},
		{"staging", "", "", false, false},
		{"staging", "1", "", false, false},
		{"staging", "", "key", false, false},
		{"staging", "1", "key", true, false},
	} {
		t.Setenv("APP_ENV", c.env)
		t.Setenv("IPAYMU_VA", c.va)
		t.Setenv("IPAYMU_API_KEY", c.key)
		t.Setenv("IPAYMU_CALLBACK_URL", "https://api.heycloud.id/api/v1/webhooks/ipaymu")
		if c.env == "staging" {
			t.Setenv("WEB_URL", "https://heycloud.id")
			t.Setenv("API_URL", "https://api.heycloud.id")
			t.Setenv("CORS_ALLOWED_ORIGINS", "https://heycloud.id")
		}
		got, err := Load()
		if err != nil || got.HasIPaymu() != c.ipaymu || got.UseMockPayments() != c.mock {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestLoadPort(t *testing.T) {
	setValid(t)
	for value, want := range map[string]string{"": "3039", "4000": "4000"} {
		t.Setenv("PORT", value)
		c, err := Load()
		if err != nil || c.HTTPAddr != ":"+want || c.APIURL != "http://localhost:"+want {
			t.Fatalf("PORT=%q: %+v, %v", value, c, err)
		}
	}
	for _, value := range []string{":3039", "0", "70000"} {
		t.Setenv("PORT", value)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "PORT") {
			t.Errorf("PORT=%q must be refused, got %v", value, err)
		}
	}
}

func TestLoadAPIURL(t *testing.T) {
	setValid(t)
	for value, valid := range map[string]bool{"": true, "https://api.heycloud.id/": true, "api.heycloud.id": false, "https://heycloud.id/api": false} {
		t.Setenv("API_URL", value)
		if _, err := Load(); valid != (err == nil) || err != nil && !strings.Contains(err.Error(), "API_URL") {
			t.Errorf("API_URL %q: %v", value, err)
		}
	}
	t.Setenv("API_URL", "")
	t.Setenv("APP_ENV", "staging")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "API_URL must start with https://") {
		t.Errorf("plain http must be refused outside development, got %v", err)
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

func TestLoadRegistrar(t *testing.T) {
	setValid(t)
	t.Setenv("RNA_API_KEY", "key")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "set together") || !strings.Contains(err.Error(), "ORCHESTRATOR_MODE=live") {
		t.Fatalf("half a configuration must be refused, got %v", err)
	}
	t.Setenv("RNA_RESELLER_ID", "77")
	t.Setenv("ORCHESTRATOR_MODE", "live")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMail(t *testing.T) {
	setValid(t)
	t.Setenv("MAIL_FROM", "no-reply@heycloud.id")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SMTP_HOST") {
		t.Errorf("a sender without a server must be refused, got %v", err)
	}
	t.Setenv("SMTP_HOST", "smtp.example.com")
	t.Setenv("SMTP_USERNAME", "user")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SMTP_PASSWORD") {
		t.Errorf("half a credential must be refused, got %v", err)
	}
	t.Setenv("SMTP_PASSWORD", "secret")
	t.Setenv("MAIL_FROM", "Hey Cloud <no-reply@heycloud.id>")
	if c, err := Load(); err != nil || c.SMTPPort != 587 {
		t.Error(c, err)
	}
	t.Setenv("MAIL_FROM", "Hey Cloud")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "MAIL_FROM") {
		t.Errorf("a sender without an address must be refused, got %v", err)
	}
}

func TestLoadBackup(t *testing.T) {
	setValid(t)
	t.Setenv("ORCHESTRATOR_MODE", "live")
	t.Setenv("BACKUP_S3_ENDPOINT", "https://s3.example.com/my-bucket")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "must be set together") || !strings.Contains(err.Error(), "without the bucket") {
		t.Errorf("got %v", err)
	}
	for k, v := range map[string]string{"ENDPOINT": "https://s3.example.com", "BUCKET": "b", "ACCESS_KEY_ID": "id", "SECRET_ACCESS_KEY": "secret"} {
		t.Setenv("BACKUP_S3_"+k, v)
	}
	if c, err := Load(); err != nil || c.BackupRetentionDays != 1 {
		t.Errorf("got %v", err)
	}
	t.Setenv("ORCHESTRATOR_MODE", "mock")
	if _, err := Load(); err == nil {
		t.Error("simulated databases must not reach real storage")
	}
}

func TestLoadDatabase(t *testing.T) {
	setValid(t)
	if c, err := Load(); err != nil || c.DBDSN != "x" {
		t.Fatalf("DB_DSN alone must still work, got %v", err)
	}
	t.Setenv("DB_HOST", "db.example.com")
	_, err := Load()
	for _, want := range []string{"DB_NAME", "DB_USER", "DB_PASSWORD"} {
		if err == nil || !strings.Contains(err.Error(), want+" is required") {
			t.Errorf("expected a problem with %s, got %v", want, err)
		}
	}
	password := `p@ss:w/rd?#%41&(x)=" '`
	for k, v := range map[string]string{"DB_NAME": "hey_cloud", "DB_USER": "hey_cloud", "DB_PASSWORD": password} {
		t.Setenv(k, v)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	got, err := mysql.ParseDSN(c.DBDSN)
	if err != nil {
		t.Fatal(err)
	}
	if got.Addr != "db.example.com:3306" || got.DBName != "hey_cloud" || got.User != "hey_cloud" || got.Passwd != password {
		t.Errorf("the separate settings must win over DB_DSN and arrive unchanged, got %+v", got)
	}
	if !strings.Contains(c.DBDSN, "charset=utf8mb4") {
		t.Error("the connection must use utf8mb4")
	}
	t.Setenv("DB_PORT", "abc")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "DB_PORT") {
		t.Errorf("a wrong port must be refused, got %v", err)
	}
}
