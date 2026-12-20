package config

import (
	"errors"
	"log"
	"net/url"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

// ServerConfig holds server-related settings.
type ServerConfig struct {
	Port string
	Host string
}

// DatabaseConfig holds settings for the PostgreSQL database.
type DatabaseConfig struct {
	URL                 string
	MigrationsPath      string
	AllowMemoryFallback bool
}

// Config is the top-level configuration structure.
type Config struct {
	WorkspaceID string
	Server      ServerConfig
	Database    DatabaseConfig
}

// Load populates the Config struct from environment variables with sensible defaults.
func Load() *Config {
	// Load .env file if it exists
	if err := godotenv.Load(); err != nil {
		log.Printf("Note: .env file not loaded: %v", err)
	}

	port := os.Getenv("SERVER_PORT")
	if port == "" {
		port = ":8080"
	} else if port[0] != ':' {
		port = ":" + port
	}

	host := os.Getenv("SERVER_HOST")
	if host == "" {
		host = "127.0.0.1"
	}

	dbURL := os.Getenv("DATABASE_URL")
	migrationsPath := os.Getenv("MIGRATIONS_PATH")
	if migrationsPath == "" {
		migrationsPath = "migrations"
	}

	workspace := os.Getenv("WORKSPACE_ID")
	if workspace == "" {
		workspace = "default"
	}
	return &Config{
		WorkspaceID: workspace,
		Server: ServerConfig{
			Port: port,
			Host: host,
		},
		Database: DatabaseConfig{
			URL:                 dbURL,
			MigrationsPath:      migrationsPath,
			AllowMemoryFallback: os.Getenv("ALLOW_MEMORY_FALLBACK") == "true",
		},
	}
}

// Validate runs before opening storage or registering provider credentials.
func (c *Config) Validate() error {
	if os.Getenv("WORKSPACES_JSON") != "" {
		switch os.Getenv("DEPLOYMENT_MODE") {
		case "", "development", "production":
		default:
			return errors.New("invalid DEPLOYMENT_MODE")
		}
		_, err := c.Workspaces()
		return err
	}
	key := os.Getenv("API_KEY")
	if c.WorkspaceID != "default" && strings.TrimSpace(key) == "" {
		return errors.New("named workspaces require API_KEY")
	}
	switch os.Getenv("DEPLOYMENT_MODE") {
	case "", "development":
		return nil
	case "production":
	default:
		return errors.New("invalid DEPLOYMENT_MODE")
	}
	if len(key) < 32 || strings.ContainsAny(key, " \r\n\t") {
		return errors.New("production requires an API_KEY of at least 32 non-space characters")
	}
	origin, err := url.Parse(os.Getenv("ALLOWED_ORIGIN"))
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || strings.Contains(origin.Host, "*") || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return errors.New("production requires a single HTTPS ALLOWED_ORIGIN")
	}
	if c.Database.URL == "" || c.Database.AllowMemoryFallback || os.Getenv("ENABLE_COMPOSE_EDITING") == "true" {
		return errors.New("production requires PostgreSQL with memory fallback and Compose editing disabled")
	}
	return nil
}
