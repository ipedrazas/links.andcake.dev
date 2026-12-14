// Package config reads process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/ipedrazas/links.andcake.dev/internal/objectstore"
)

// Config holds every setting. Each binary asks for the groups it needs.
type Config struct {
	DatabaseURL string

	// Server.
	ListenAddr         string // app origin
	SnapshotListenAddr string // snapshot origin
	AppOrigin          string // public URL of the app, e.g. https://links.andcake.dev
	SnapshotOrigin     string // public URL of the snapshot origin
	SnapshotTokenKey   []byte

	// Worker.
	ChromeURL string

	ObjectStore       objectstore.Config
	CreateBucket      bool // create the bucket at start; for local and test setups
	missing, problems []string
}

// Load reads the settings named by groups: "database", "server", "worker",
// "objectstore".
func Load(groups ...string) (Config, error) {
	c := Config{}
	for _, group := range groups {
		switch group {
		case "database":
			c.DatabaseURL = c.require("DATABASE_URL")
		case "server":
			c.ListenAddr = envOr("LISTEN_ADDR", ":8080")
			c.SnapshotListenAddr = envOr("SNAPSHOT_LISTEN_ADDR", ":8081")
			c.AppOrigin = c.origin("APP_ORIGIN")
			c.SnapshotOrigin = c.origin("SNAPSHOT_ORIGIN")
			c.SnapshotTokenKey = []byte(c.require("SNAPSHOT_TOKEN_KEY"))
			if c.AppOrigin != "" && c.AppOrigin == c.SnapshotOrigin {
				c.problems = append(c.problems, "APP_ORIGIN and SNAPSHOT_ORIGIN must differ: snapshots are isolated by being on another origin")
			}
		case "worker":
			c.ChromeURL = c.require("CHROME_URL")
		case "objectstore":
			c.ObjectStore = objectstore.Config{
				Endpoint:  c.require("S3_ENDPOINT"),
				Region:    envOr("S3_REGION", "auto"),
				Bucket:    c.require("S3_BUCKET"),
				AccessKey: c.require("S3_ACCESS_KEY"),
				SecretKey: c.require("S3_SECRET_KEY"),
			}
			c.CreateBucket = os.Getenv("S3_CREATE_BUCKET") == "true"
		default:
			return Config{}, fmt.Errorf("unknown config group %q", group)
		}
	}

	if len(c.missing) > 0 {
		c.problems = append(c.problems, "not set: "+strings.Join(c.missing, ", "))
	}
	if len(c.problems) > 0 {
		return Config{}, errors.New("configuration: " + strings.Join(c.problems, "; "))
	}
	return c, nil
}

func (c *Config) require(key string) string {
	value := os.Getenv(key)
	if value == "" {
		c.missing = append(c.missing, key)
	}
	return value
}

// origin reads a required setting that must be a bare origin: scheme and
// host, no path.
func (c *Config) origin(key string) string {
	value := strings.TrimRight(c.require(key), "/")
	if value == "" {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" {
		c.problems = append(c.problems, key+" must be an origin such as https://example.com")
	}
	return value
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
