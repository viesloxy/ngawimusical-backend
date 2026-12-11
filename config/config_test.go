package config

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLoadReadsEnvironment(t *testing.T) {
	t.Setenv("APP_PORT", "9090")
	t.Setenv("DB_NAME", "ngawimusical_test")
	t.Setenv("HOLD_TTL", "5m")
	t.Setenv("JWT_ACCESS_TTL", "20m")
	t.Setenv("METRICS_ENABLED", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.App.Port != 9090 {
		t.Fatalf("App.Port = %d, want 9090", cfg.App.Port)
	}
	if cfg.DB.Name != "ngawimusical_test" {
		t.Fatalf("DB.Name = %q, want ngawimusical_test", cfg.DB.Name)
	}
	if cfg.Business.HoldTTL != 5*time.Minute {
		t.Fatalf("HoldTTL = %v, want 5m", cfg.Business.HoldTTL)
	}
	if cfg.Auth.AccessTTL != 20*time.Minute {
		t.Fatalf("AccessTTL = %v, want 20m", cfg.Auth.AccessTTL)
	}
	if cfg.Observability.MetricsEnabled {
		t.Fatal("MetricsEnabled = true, want false")
	}
}

func TestLoadRejectsInvalidDuration(t *testing.T) {
	t.Setenv("HOLD_TTL", "sepuluh menit")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error")
	}
}

func TestLoadRejectsInvalidPort(t *testing.T) {
	t.Setenv("APP_PORT", "70000")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error")
	}
}

func TestLoadRejectsZeroWorkerInterval(t *testing.T) {
	t.Setenv("OUTBOX_RELAY_INTERVAL", "0s")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error")
	}
}

func TestDBConfigDSN(t *testing.T) {
	cfg := DBConfig{
		Host:     "127.0.0.1",
		Port:     "5432",
		User:     "ngawimusical",
		Password: "p@ss word",
		Name:     "ngawimusical",
		SSLMode:  "disable",
	}

	parsed, err := url.Parse(cfg.DSN())
	if err != nil {
		t.Fatalf("url.Parse() error = %v", err)
	}
	if parsed.Scheme != "postgres" {
		t.Fatalf("scheme = %q, want postgres", parsed.Scheme)
	}
	if parsed.Host != "127.0.0.1:5432" {
		t.Fatalf("host = %q, want 127.0.0.1:5432", parsed.Host)
	}
	if parsed.User.Username() != "ngawimusical" {
		t.Fatalf("user = %q, want ngawimusical", parsed.User.Username())
	}
	password, _ := parsed.User.Password()
	if password != "p@ss word" {
		t.Fatalf("password = %q, want p@ss word", password)
	}
	if !strings.HasSuffix(parsed.Path, "/ngawimusical") {
		t.Fatalf("path = %q, want /ngawimusical", parsed.Path)
	}
	if parsed.Query().Get("sslmode") != "disable" {
		t.Fatalf("sslmode = %q, want disable", parsed.Query().Get("sslmode"))
	}
}

// productionEnv mengisi seluruh nilai yang wajib berbeda dari bawaan pengembangan.
func productionEnv(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENV", "production")
	t.Setenv("JWT_ACCESS_SECRET", strings.Repeat("a", 40))
	t.Setenv("ADMISSION_PASS_SECRET", strings.Repeat("b", 40))
	t.Setenv("CURSOR_SECRET", strings.Repeat("c", 40))
	t.Setenv("TICKET_TOKEN_ENC_KEY", strings.Repeat("k", 32))
	t.Setenv("DB_PASSWORD", "kata-sandi-produksi-yang-kuat")
	t.Setenv("DB_SSLMODE", "require")
}

func TestProductionAcceptsFullyConfiguredEnvironment(t *testing.T) {
	productionEnv(t)
	if _, err := Load(); err != nil {
		t.Fatalf("Load() = %v; want valid", err)
	}
}

func TestProductionRejectsUnsafeValues(t *testing.T) {
	cases := map[string]struct{ key, value, want string }{
		"secret JWT bawaan":      {"JWT_ACCESS_SECRET", "development-access-secret-change-me", "JWT_ACCESS_SECRET"},
		"secret JWT pendek":      {"JWT_ACCESS_SECRET", "pendek", "JWT_ACCESS_SECRET"},
		"secret admission sama":  {"ADMISSION_PASS_SECRET", strings.Repeat("a", 40), "berbeda"},
		"secret cursor sama":     {"CURSOR_SECRET", strings.Repeat("a", 40), "berbeda"},
		"kunci tiket bukan 32 B": {"TICKET_TOKEN_ENC_KEY", "terlalu-pendek", "TICKET_TOKEN_ENC_KEY"},
		"password DB bawaan":     {"DB_PASSWORD", "ngawimusical", "DB_PASSWORD"},
		"sslmode disable":        {"DB_SSLMODE", "disable", "DB_SSLMODE"},
	}
	for name, c := range cases {
		productionEnv(t)
		t.Setenv(c.key, c.value)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err=%v; want galat yang menyebut %q", name, err, c.want)
		}
	}
}

func TestDevelopmentKeepsConvenientDefaults(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	if _, err := Load(); err != nil {
		t.Fatalf("pengembangan harus tetap jalan dengan nilai bawaan: %v", err)
	}
}

func TestLoadRejectsNonsensicalAuthLimits(t *testing.T) {
	for key, value := range map[string]string{
		"LOGIN_RATE_LIMIT_PER_MINUTE":    "0",
		"REGISTER_RATE_LIMIT_PER_MINUTE": "-1",
		"JWT_ACCESS_TTL":                 "0s",
		"REFRESH_TOKEN_TTL":              "-5m",
		"BCRYPT_COST":                    "40",
		"BCRYPT_COST_LOW":                "",
	} {
		if value == "" {
			continue
		}
		t.Setenv(key, value)
		if _, err := Load(); err == nil {
			t.Errorf("%s=%s harus ditolak", key, value)
		}
		t.Setenv(key, "")
	}
}

func TestTicketKeyAcceptsBase64OrRaw32Bytes(t *testing.T) {
	raw := strings.Repeat("k", 32)
	for name, value := range map[string]string{
		"base64": base64.StdEncoding.EncodeToString([]byte(raw)),
		"mentah": raw,
	} {
		key, err := AuthConfig{TicketTokenEncKey: value}.TicketKey()
		if err != nil || string(key) != raw {
			t.Errorf("%s: key=%q err=%v; want 32 byte yang sama", name, key, err)
		}
	}
	if _, err := (AuthConfig{TicketTokenEncKey: "terlalu-pendek"}).TicketKey(); err == nil {
		t.Error("key bukan 32 byte harus ditolak")
	}
}
