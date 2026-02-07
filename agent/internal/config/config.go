package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type Config struct {
	ControlPlaneAddress string
	AgentID             string
	AgentVersion        string
	APIVersion          string

	CACertFile     string
	ClientCertFile string
	ClientKeyFile  string

	HeartbeatInterval time.Duration
	BackoffBase       time.Duration
	BackoffMax        time.Duration
	BackoffJitter     float64

	CheckpointPath string
}

// Build-time defaults (overridable with: go build -ldflags "-X <var>=<value>").
var (
	defaultControlPlaneAddress = "localhost:8443"
	defaultAgentVersion        = "dev"
	defaultAPIVersion          = "v1"
	defaultHeartbeatInterval   = "5s"
	defaultReconnectBase       = "1s"
	defaultReconnectMax        = "60s"
	defaultReconnectJitter     = "0.25"
	defaultCheckpointPath      = ""
	defaultCACertPath          = ""
	defaultAgentCertPath       = ""
	defaultAgentKeyPath        = ""
)

func Load() (Config, error) {
	hostname, _ := os.Hostname()
	homeDir, _ := os.UserHomeDir()
	checkpointFallback := defaultCheckpointPath
	if checkpointFallback == "" {
		checkpointFallback = filepath.Join(homeDir, ".remote-controller", "checkpoint.json")
	}

	cfg := Config{
		ControlPlaneAddress: envOrDefault("CONTROL_PLANE_ADDR", defaultControlPlaneAddress),
		AgentID:             envOrDefault("AGENT_ID", hostname),
		AgentVersion:        envOrDefault("AGENT_VERSION", defaultAgentVersion),
		APIVersion:          envOrDefault("API_VERSION", defaultAPIVersion),
		CACertFile:          envOrDefault("CA_CERT_FILE", defaultCACertPath),
		ClientCertFile:      envOrDefault("AGENT_CERT_FILE", defaultAgentCertPath),
		ClientKeyFile:       envOrDefault("AGENT_KEY_FILE", defaultAgentKeyPath),
		HeartbeatInterval:   durationOrDefault("HEARTBEAT_INTERVAL", parseDurationOr(defaultHeartbeatInterval, 5*time.Second)),
		BackoffBase:         durationOrDefault("RECONNECT_BASE", parseDurationOr(defaultReconnectBase, 1*time.Second)),
		BackoffMax:          durationOrDefault("RECONNECT_MAX", parseDurationOr(defaultReconnectMax, 60*time.Second)),
		BackoffJitter:       floatOrDefault("RECONNECT_JITTER", parseFloatOr(defaultReconnectJitter, 0.25)),
		CheckpointPath:      envOrDefault("CHECKPOINT_PATH", checkpointFallback),
	}

	if cfg.ControlPlaneAddress == "" {
		return Config{}, fmt.Errorf("CONTROL_PLANE_ADDR is required")
	}
	if cfg.AgentID == "" {
		return Config{}, fmt.Errorf("AGENT_ID is required")
	}
	if cfg.CACertFile == "" || cfg.ClientCertFile == "" || cfg.ClientKeyFile == "" {
		return Config{}, fmt.Errorf("CA_CERT_FILE, AGENT_CERT_FILE, and AGENT_KEY_FILE are required")
	}
	return cfg, nil
}

func envOrDefault(name, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	return value
}

func durationOrDefault(name string, fallback time.Duration) time.Duration {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func floatOrDefault(name string, fallback float64) float64 {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func parseDurationOr(value string, fallback time.Duration) time.Duration {
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func parseFloatOr(value string, fallback float64) float64 {
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}
