// Package config reads process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/ipedrazas/links.andcake.dev/internal/mail"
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
	// TrustProxy says the server sits behind our own reverse proxy, so the
	// visitor's address is the one the proxy reports.
	TrustProxy bool
	// Limits on sign-in links per hour; zero means the default.
	LinksPerEmail, LinksPerIP int

	// Mail, for the worker. AppOrigin is needed too: links point to it.
	Mail mail.Config

	// Worker.
	ChromeURL string

	ObjectStore       objectstore.Config
	CreateBucket      bool // create the bucket at start; for local and test setups
	missing, problems []string
}

// Load reads the settings named by groups: "database", "server", "worker",
// "mail", "objectstore".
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
			c.TrustProxy = os.Getenv("TRUST_PROXY") == "true"
			c.LinksPerEmail = c.count("LINKS_PER_EMAIL_PER_HOUR")
			c.LinksPerIP = c.count("LINKS_PER_IP_PER_HOUR")
		case "worker":
			c.ChromeURL = c.require("CHROME_URL")
		case "mail":
			c.AppOrigin = c.origin("APP_ORIGIN")
			c.Mail = mail.Config{
				From:         c.require("MAIL_FROM"),
				ResendAPIKey: os.Getenv("RESEND_API_KEY"),
				SMTPAddr:     os.Getenv("SMTP_ADDR"),
			}
			if (c.Mail.ResendAPIKey == "") == (c.Mail.SMTPAddr == "") {
				c.problems = append(c.problems, "set exactly one of RESEND_API_KEY and SMTP_ADDR")
			}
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

// count reads an optional setting that must be a positive whole number.
// Unset is zero.
func (c *Config) count(key string) int {
	value := os.Getenv(key)
	if value == "" {
		return 0
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		c.problems = append(c.problems, key+" must be a whole number above zero")
		return 0
	}
	return n
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
