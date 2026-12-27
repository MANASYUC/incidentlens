package config

import (
	"strings"
	"testing"
)

func TestProductionRefusesUnsafeSecrets(t *testing.T) {
	good := Config{Production: true, DatabaseURL: "postgres://db",
		DashboardToken: strings.Repeat("d", 32), AdminToken: strings.Repeat("a", 32),
		IngestToken: strings.Repeat("i", 32), SessionSecret: strings.Repeat("s", 32)}
	if err := good.ValidateAPI(); err != nil {
		t.Fatalf("safe settings refused: %v", err)
	}
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"no dashboard token":  {func(c *Config) { c.DashboardToken = "" }, "DASHBOARD_TOKEN is required"},
		"development default": {func(c *Config) { c.IngestToken = "dev-ingest-token" }, "INGEST_TOKEN must be at least"},
		"shared token":        {func(c *Config) { c.AdminToken = c.IngestToken }, "INGEST_TOKEN must differ from ADMIN_TOKEN"},
		"no session secret":   {func(c *Config) { c.SessionSecret = "" }, "SESSION_SECRET is required"},
		"no database":         {func(c *Config) { c.DatabaseURL = "" }, "DATABASE_URL is required"},
	} {
		c := good
		tc.change(&c)
		err := c.ValidateAPI()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), strings.Repeat("i", 32)) {
			t.Errorf("%s: the error prints a secret", name)
		}
		c.Production = false
		if err := c.ValidateAPI(); err != nil {
			t.Errorf("%s: refused outside production: %v", name, err)
		}
	}
}
