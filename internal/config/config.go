package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
)

// Config holds runtime settings loaded from environment variables.
type Config struct {
	Env                  string
	Port                 string
	PublicOrigin         string
	DatabaseURL          string
	RedisURL             string
	ModelRequestMaxBytes int64
	MasterEncryptionKey  []byte
	SMTPHost             string
	SMTPPort             string
	SMTPUser             string
	SMTPPass             string
	SMTPFrom             string
}

// Load reads Config from environment variables with safe development defaults.
func Load() (Config, error) {
	env := getEnv("ENV", "dev")
	port := getEnv("PORT", "8080")
	publicOrigin := strings.TrimRight(getEnv("PUBLIC_ORIGIN", "http://localhost:"+port), "/")
	dbURL := getEnv("DATABASE_URL", "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi?sslmode=disable")

	limit, err := strconv.ParseInt(getEnv("MODEL_REQUEST_MAX_BYTES", "8388608"), 10, 64)
	if err != nil || limit < 1 {
		return Config{}, fmt.Errorf("MODEL_REQUEST_MAX_BYTES must be a positive integer")
	}

	keyRaw := strings.TrimSpace(os.Getenv("MASTER_ENCRYPTION_KEY"))
	var masterKey []byte
	if keyRaw == "" {
		if env == "prod" {
			return Config{}, fmt.Errorf("MASTER_ENCRYPTION_KEY is required in prod")
		}
		masterKey = make([]byte, 32)
		if _, err := rand.Read(masterKey); err != nil {
			return Config{}, fmt.Errorf("generate dev key: %w", err)
		}
		slog.Warn("MASTER_ENCRYPTION_KEY not set; using ephemeral development key")
	} else {
		var err error
		masterKey, err = decodeKey32(keyRaw)
		if err != nil {
			return Config{}, fmt.Errorf("invalid MASTER_ENCRYPTION_KEY: %w", err)
		}
	}

	return Config{
		Env:                  env,
		Port:                 port,
		PublicOrigin:         publicOrigin,
		DatabaseURL:          dbURL,
		ModelRequestMaxBytes: limit,
		RedisURL:             getEnv("REDIS_URL", ""),
		MasterEncryptionKey:  masterKey,
		SMTPHost:             getEnv("SMTP_HOST", ""),
		SMTPPort:             getEnv("SMTP_PORT", "587"),
		SMTPUser:             getEnv("SMTP_USER", ""),
		SMTPPass:             getEnv("SMTP_PASS", ""),
		SMTPFrom:             getEnv("SMTP_FROM", ""),
	}, nil
}

func decodeKey32(raw string) ([]byte, error) {
	if b, err := hex.DecodeString(raw); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, fmt.Errorf("expected 32-byte hex (64 chars) or base64 key")
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
