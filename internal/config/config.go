package config

import (
	"errors"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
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

// DecisionConfig holds optional settings for a pluggable non-generative classifier backend.
type DecisionConfig struct {
	BackendName   string
	BackendURL    string
	AllowedHosts  []string
	CredentialID  string
	Timeout       time.Duration
	Model         string
	LocalOnly     bool
	FallbackToLLM bool
	timeoutErr    error
}

// Config is the top-level configuration structure.
type Config struct {
	WorkspaceID string
	Server      ServerConfig
	Database    DatabaseConfig
	Decision    DecisionConfig
}

func parseCommaList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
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

	decName := strings.TrimSpace(os.Getenv("DECISION_BACKEND_NAME"))
	if decName == "" {
		decName = "http-classifier"
	}
	decTimeout := 10 * time.Second
	var decTimeoutErr error
	if rawTimeout := strings.TrimSpace(os.Getenv("DECISION_BACKEND_TIMEOUT_MS")); rawTimeout != "" {
		ms, err := strconv.Atoi(rawTimeout)
		if err != nil || ms <= 0 {
			decTimeoutErr = errors.New("DECISION_BACKEND_TIMEOUT_MS must be a positive integer")
		} else {
			decTimeout = time.Duration(ms) * time.Millisecond
		}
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
		Decision: DecisionConfig{
			BackendName:   decName,
			BackendURL:    strings.TrimSpace(os.Getenv("DECISION_BACKEND_URL")),
			AllowedHosts:  parseCommaList(os.Getenv("DECISION_BACKEND_ALLOWED_HOSTS")),
			CredentialID:  strings.TrimSpace(os.Getenv("DECISION_BACKEND_CREDENTIAL_ID")),
			Timeout:       decTimeout,
			Model:         strings.TrimSpace(os.Getenv("DECISION_BACKEND_MODEL")),
			LocalOnly:     os.Getenv("DECISION_BACKEND_LOCAL_ONLY") == "true",
			FallbackToLLM: os.Getenv("DECISION_BACKEND_FALLBACK_LLM") == "true",
			timeoutErr:    decTimeoutErr,
		},
	}
}

// Validate runs before opening storage or registering provider credentials.
func (c *Config) Validate() error {
	if c.Decision.timeoutErr != nil {
		return c.Decision.timeoutErr
	}
	if c.Decision.BackendURL != "" {
		if _, _, err := executor.ValidateClassifierEndpoint(c.Decision.BackendURL, c.Decision.AllowedHosts, c.Decision.LocalOnly); err != nil {
			return err
		}
	}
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
