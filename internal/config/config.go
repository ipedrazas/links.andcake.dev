// Package config reads process configuration from the environment.
package config

import (
	"errors"
	"os"
)

// Config holds the settings shared by the server, worker and migrate binaries.
type Config struct {
	DatabaseURL string
	ListenAddr  string
}

// Load reads configuration from environment variables.
func Load() (Config, error) {
	cfg := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		ListenAddr:  os.Getenv("LISTEN_ADDR"),
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is not set")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8080"
	}
	return cfg, nil
}
