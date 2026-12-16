package config

import (
	"strings"
	"testing"
)

func setServerEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("APP_ORIGIN", "https://app.example/")
	t.Setenv("SNAPSHOT_ORIGIN", "https://snap.example")
	t.Setenv("SNAPSHOT_TOKEN_KEY", strings.Repeat("k", 32))
}

func TestLoadServer(t *testing.T) {
	setServerEnv(t)
	c, err := Load("database", "server")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.AppOrigin != "https://app.example" {
		t.Errorf("AppOrigin = %q, want the trailing slash removed", c.AppOrigin)
	}
	if c.ListenAddr != ":8080" || c.SnapshotListenAddr != ":8081" {
		t.Errorf("listen addresses = %q, %q; want defaults", c.ListenAddr, c.SnapshotListenAddr)
	}
}

func TestLoadReportsEverythingMissingAtOnce(t *testing.T) {
	for _, key := range []string{"DATABASE_URL", "APP_ORIGIN", "SNAPSHOT_ORIGIN", "SNAPSHOT_TOKEN_KEY"} {
		t.Setenv(key, "")
	}
	_, err := Load("database", "server")
	if err == nil {
		t.Fatal("Load succeeded with nothing set")
	}
	for _, key := range []string{"DATABASE_URL", "APP_ORIGIN", "SNAPSHOT_ORIGIN", "SNAPSHOT_TOKEN_KEY"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error %q does not mention %s", err, key)
		}
	}
}

func TestLoadRejectsBadOrigins(t *testing.T) {
	tests := map[string][2]string{
		"same origin for both": {"https://a.example", "https://a.example"},
		"origin with a path":   {"https://a.example/app", "https://b.example"},
		"not a URL":            {"a.example", "https://b.example"},
	}
	for name, origins := range tests {
		t.Run(name, func(t *testing.T) {
			setServerEnv(t)
			t.Setenv("APP_ORIGIN", origins[0])
			t.Setenv("SNAPSHOT_ORIGIN", origins[1])
			if _, err := Load("database", "server"); err == nil {
				t.Error("Load succeeded")
			}
		})
	}
}

func TestLoadMail(t *testing.T) {
	t.Setenv("APP_ORIGIN", "https://app.example")
	t.Setenv("MAIL_FROM", "App <app@example.com>")

	for name, c := range map[string]struct {
		resend, smtp string
		ok           bool
	}{
		"resend":  {"key", "", true},
		"smtp":    {"", "mailpit:1025", true},
		"neither": {"", "", false},
		"both":    {"key", "mailpit:1025", false},
	} {
		t.Setenv("RESEND_API_KEY", c.resend)
		t.Setenv("SMTP_ADDR", c.smtp)
		cfg, err := Load("mail")
		if (err == nil) != c.ok {
			t.Errorf("%s: error %v, want ok=%v", name, err, c.ok)
		}
		if c.ok && (cfg.AppOrigin != "https://app.example" || cfg.Mail.From != "App <app@example.com>") {
			t.Errorf("%s: config = %+v", name, cfg)
		}
	}
}

func TestLoadLinkLimits(t *testing.T) {
	setServerEnv(t)
	t.Setenv("LINKS_PER_IP_PER_HOUR", "40")
	t.Setenv("TRUST_PROXY", "true")
	cfg, err := Load("server")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LinksPerIP != 40 || cfg.LinksPerEmail != 0 || !cfg.TrustProxy {
		t.Errorf("config = %+v", cfg)
	}
	for _, bad := range []string{"0", "-1", "many"} {
		t.Setenv("LINKS_PER_EMAIL_PER_HOUR", bad)
		if _, err := Load("server"); err == nil || !strings.Contains(err.Error(), "LINKS_PER_EMAIL_PER_HOUR") {
			t.Errorf("%q: error %v, want it to name the setting", bad, err)
		}
	}
}
