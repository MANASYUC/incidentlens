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

func TestDetectionLimits(t *testing.T) {
	c, err := Load()
	if err != nil || c.MaxErrorRate != 0.05 || c.MaxP95Ms != 500 || len(c.MaxP95ByService) != 0 {
		t.Fatalf("defaults = %+v, %v", c, err)
	}
	t.Setenv("DETECT_ERROR_PERCENT", "2.5")
	t.Setenv("DETECT_P95_MS", "800")
	t.Setenv("DETECT_P95_MS_BY_SERVICE", "reports=5000, uploads = 3000,")
	c, err = Load()
	if err != nil || c.MaxErrorRate != 0.025 || c.MaxP95Ms != 800 || c.MaxP95ByService["reports"] != 5000 || c.MaxP95ByService["uploads"] != 3000 {
		t.Fatalf("settings = %+v, %v", c, err)
	}
	for key, bad := range map[string][]string{
		"DETECT_ERROR_PERCENT":     {"5%", "0", "NaN", "200"},
		"DETECT_P95_MS":            {"500ms", "-1"},
		"DETECT_P95_MS_BY_SERVICE": {"reports", "=5", "reports=fast", "reports=0", "reports=NaN"},
	} {
		for _, v := range bad {
			t.Run(key+"="+v, func(t *testing.T) {
				t.Setenv(key, v)
				if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("err = %v, want one that names %s", err, key)
				}
			})
		}
	}
}

func TestAlertSettings(t *testing.T) {
	t.Setenv("ALERT_ENVIRONMENTS", " Prod, staging,")
	t.Setenv("DASHBOARD_URL", "https://lens.example.com")
	c, err := Load()
	if err != nil || len(c.AlertEnvironments) != 2 || c.AlertEnvironments[0] != "production" || c.AlertEnvironments[1] != "staging" {
		t.Errorf("environments = %q, %v", c.AlertEnvironments, err)
	}
	t.Setenv("DASHBOARD_URL", "javascript:alert(1)")
	if _, err := Load(); err == nil {
		t.Error("accepted a dashboard address that is not a web address")
	}
}
