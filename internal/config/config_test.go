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
