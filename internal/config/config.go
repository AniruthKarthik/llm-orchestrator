package config

import (
	"log"
	"os"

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
	Server   ServerConfig
	Database DatabaseConfig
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

	return &Config{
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
