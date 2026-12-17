package builder

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Profile struct {
	Name       string            `json:"name"`
	Build      BuildProfile      `json:"build"`
	Agent      AgentProfile      `json:"agent"`
	RemoteHost RemoteHostProfile `json:"remote_host"`
}

type BuildProfile struct {
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	OutputDir string `json:"output_dir"`
	// RustTarget overrides the agent's Rust target triple derived from
	// GOOS/GOARCH, for example "x86_64-unknown-linux-musl".
	RustTarget string `json:"rust_target,omitempty"`
}

type AgentProfile struct {
	ControlPlaneAddress string  `json:"control_plane_address"`
	AgentID             string  `json:"agent_id"`
	AgentVersion        string  `json:"agent_version"`
	APIVersion          string  `json:"api_version"`
	HeartbeatInterval   string  `json:"heartbeat_interval"`
	ReconnectBase       string  `json:"reconnect_base"`
	ReconnectMax        string  `json:"reconnect_max"`
	ReconnectJitter     float64 `json:"reconnect_jitter"`
	CheckpointPath      string  `json:"checkpoint_path"`
	CACertPath          string  `json:"ca_cert_path"`
	CertPath            string  `json:"cert_path"`
	KeyPath             string  `json:"key_path"`
	// DisabledFeatures lists interactive features the agent refuses
	// ("desktop", "terminal", "files"). Listing "desktop" also leaves screen
	// capture and input injection out of the binary.
	DisabledFeatures []string `json:"disabled_features,omitempty"`
}

type RemoteHostProfile struct {
	GRPCListen      string `json:"grpc_listen"`
	HTTPListen      string `json:"http_listen"`
	DatabaseURL     string `json:"database_url"`
	MigrationsDir   string `json:"migrations_dir"`
	OutputRetention string `json:"output_retention"`
	DevToken        string `json:"dev_token"`
	OIDCIssuerURL   string `json:"oidc_issuer_url"`
	OIDCAudience    string `json:"oidc_audience"`
	CACertPath      string `json:"ca_cert_path"`
	ServerCertPath  string `json:"server_cert_path"`
	ServerKeyPath   string `json:"server_key_path"`
}

func DefaultProfile() Profile {
	return Profile{
		Name: "default",
		Build: BuildProfile{
			GOOS:      "linux",
			GOARCH:    "amd64",
			OutputDir: "build/default",
		},
		Agent: AgentProfile{
			ControlPlaneAddress: "control-plane.example.com:8443",
			AgentID:             "",
			AgentVersion:        "v1.0.0",
			APIVersion:          "v1",
			HeartbeatInterval:   "5s",
			ReconnectBase:       "1s",
			ReconnectMax:        "60s",
			ReconnectJitter:     0.25,
			CheckpointPath:      "/var/lib/remote-controller/checkpoint.json",
			CACertPath:          "/etc/remote-controller/ca.crt",
			CertPath:            "/etc/remote-controller/agent.crt",
			KeyPath:             "/etc/remote-controller/agent.key",
		},
		RemoteHost: RemoteHostProfile{
			GRPCListen:      ":8443",
			HTTPListen:      ":8080",
			DatabaseURL:     "postgres://remotecontroller:change-me@127.0.0.1:5432/remote_controller?sslmode=disable",
			MigrationsDir:   "/opt/remote-controller/migrations",
			OutputRetention: "168h",
			DevToken:        "",
			OIDCIssuerURL:   "",
			OIDCAudience:    "",
			CACertPath:      "/etc/remote-controller/ca.crt",
			ServerCertPath:  "/etc/remote-controller/server.crt",
			ServerKeyPath:   "/etc/remote-controller/server.key",
		},
	}
}

func LoadProfile(path string) (Profile, error) {
	profile := DefaultProfile()
	payload, err := os.ReadFile(path)
	if err != nil {
		return Profile{}, fmt.Errorf("read profile: %w", err)
	}
	if err := json.Unmarshal(payload, &profile); err != nil {
		return Profile{}, fmt.Errorf("parse profile JSON: %w", err)
	}
	applyProfileDefaults(&profile)
	if err := validateProfile(profile); err != nil {
		return Profile{}, err
	}
	return profile, nil
}

func SaveProfile(path string, profile Profile) error {
	applyProfileDefaults(&profile)
	if err := validateProfile(profile); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create profile directory: %w", err)
	}
	payload, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal profile: %w", err)
	}
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		return fmt.Errorf("write profile: %w", err)
	}
	return nil
}

func applyProfileDefaults(profile *Profile) {
	defaults := DefaultProfile()

	if strings.TrimSpace(profile.Name) == "" {
		profile.Name = defaults.Name
	}
	if strings.TrimSpace(profile.Build.GOOS) == "" {
		profile.Build.GOOS = defaults.Build.GOOS
	}
	if strings.TrimSpace(profile.Build.GOARCH) == "" {
		profile.Build.GOARCH = defaults.Build.GOARCH
	}
	if strings.TrimSpace(profile.Build.OutputDir) == "" {
		profile.Build.OutputDir = defaults.Build.OutputDir
	}

	if strings.TrimSpace(profile.Agent.ControlPlaneAddress) == "" {
		profile.Agent.ControlPlaneAddress = defaults.Agent.ControlPlaneAddress
	}
	if strings.TrimSpace(profile.Agent.AgentVersion) == "" {
		profile.Agent.AgentVersion = defaults.Agent.AgentVersion
	}
	if strings.TrimSpace(profile.Agent.APIVersion) == "" {
		profile.Agent.APIVersion = defaults.Agent.APIVersion
	}
	if strings.TrimSpace(profile.Agent.HeartbeatInterval) == "" {
		profile.Agent.HeartbeatInterval = defaults.Agent.HeartbeatInterval
	}
	if strings.TrimSpace(profile.Agent.ReconnectBase) == "" {
		profile.Agent.ReconnectBase = defaults.Agent.ReconnectBase
	}
	if strings.TrimSpace(profile.Agent.ReconnectMax) == "" {
		profile.Agent.ReconnectMax = defaults.Agent.ReconnectMax
	}
	if strings.TrimSpace(profile.Agent.CheckpointPath) == "" {
		profile.Agent.CheckpointPath = defaults.Agent.CheckpointPath
	}
	if strings.TrimSpace(profile.Agent.CACertPath) == "" {
		profile.Agent.CACertPath = defaults.Agent.CACertPath
	}
	if strings.TrimSpace(profile.Agent.CertPath) == "" {
		profile.Agent.CertPath = defaults.Agent.CertPath
	}
	if strings.TrimSpace(profile.Agent.KeyPath) == "" {
		profile.Agent.KeyPath = defaults.Agent.KeyPath
	}

	if strings.TrimSpace(profile.RemoteHost.GRPCListen) == "" {
		profile.RemoteHost.GRPCListen = defaults.RemoteHost.GRPCListen
	}
	if strings.TrimSpace(profile.RemoteHost.HTTPListen) == "" {
		profile.RemoteHost.HTTPListen = defaults.RemoteHost.HTTPListen
	}
	if strings.TrimSpace(profile.RemoteHost.DatabaseURL) == "" {
		profile.RemoteHost.DatabaseURL = defaults.RemoteHost.DatabaseURL
	}
	if strings.TrimSpace(profile.RemoteHost.MigrationsDir) == "" {
		profile.RemoteHost.MigrationsDir = defaults.RemoteHost.MigrationsDir
	}
	if strings.TrimSpace(profile.RemoteHost.OutputRetention) == "" {
		profile.RemoteHost.OutputRetention = defaults.RemoteHost.OutputRetention
	}
	if strings.TrimSpace(profile.RemoteHost.CACertPath) == "" {
		profile.RemoteHost.CACertPath = defaults.RemoteHost.CACertPath
	}
	if strings.TrimSpace(profile.RemoteHost.ServerCertPath) == "" {
		profile.RemoteHost.ServerCertPath = defaults.RemoteHost.ServerCertPath
	}
	if strings.TrimSpace(profile.RemoteHost.ServerKeyPath) == "" {
		profile.RemoteHost.ServerKeyPath = defaults.RemoteHost.ServerKeyPath
	}
}

func validateProfile(profile Profile) error {
	if strings.TrimSpace(profile.Name) == "" {
		return fmt.Errorf("profile name is required")
	}
	if strings.TrimSpace(profile.Build.GOOS) == "" || strings.TrimSpace(profile.Build.GOARCH) == "" {
		return fmt.Errorf("build.goos and build.goarch are required")
	}
	if strings.TrimSpace(profile.Build.OutputDir) == "" {
		return fmt.Errorf("build.output_dir is required")
	}

	if strings.TrimSpace(profile.Agent.ControlPlaneAddress) == "" {
		return fmt.Errorf("agent.control_plane_address is required")
	}
	if _, _, err := net.SplitHostPort(profile.Agent.ControlPlaneAddress); err != nil {
		return fmt.Errorf("agent.control_plane_address must be host:port: %w", err)
	}
	if _, err := parseDurationField("agent.heartbeat_interval", profile.Agent.HeartbeatInterval); err != nil {
		return err
	}
	if _, err := parseDurationField("agent.reconnect_base", profile.Agent.ReconnectBase); err != nil {
		return err
	}
	if _, err := parseDurationField("agent.reconnect_max", profile.Agent.ReconnectMax); err != nil {
		return err
	}
	if profile.Agent.ReconnectJitter < 0 {
		return fmt.Errorf("agent.reconnect_jitter must be >= 0")
	}
	if profile.Agent.ReconnectJitter > 1 {
		return fmt.Errorf("agent.reconnect_jitter must be <= 1")
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "agent.checkpoint_path", value: profile.Agent.CheckpointPath},
		{name: "agent.ca_cert_path", value: profile.Agent.CACertPath},
		{name: "agent.cert_path", value: profile.Agent.CertPath},
		{name: "agent.key_path", value: profile.Agent.KeyPath},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%s is required", field.name)
		}
	}
	for _, feature := range profile.Agent.DisabledFeatures {
		if !agentFeatures[strings.TrimSpace(feature)] {
			return fmt.Errorf("agent.disabled_features: unknown feature %q (known: desktop, terminal, files)", feature)
		}
	}

	if strings.TrimSpace(profile.RemoteHost.DatabaseURL) == "" {
		return fmt.Errorf("remote_host.database_url is required")
	}
	parsedURL, err := url.Parse(profile.RemoteHost.DatabaseURL)
	if err != nil || parsedURL.Scheme == "" || parsedURL.Host == "" {
		if err == nil {
			err = fmt.Errorf("missing URL scheme or host")
		}
		return fmt.Errorf("remote_host.database_url must be a valid URL: %w", err)
	}
	if _, _, err := net.SplitHostPort(profile.RemoteHost.GRPCListen); err != nil {
		return fmt.Errorf("remote_host.grpc_listen must be host:port: %w", err)
	}
	if _, _, err := net.SplitHostPort(profile.RemoteHost.HTTPListen); err != nil {
		return fmt.Errorf("remote_host.http_listen must be host:port: %w", err)
	}
	if _, err := parseDurationField("remote_host.output_retention", profile.RemoteHost.OutputRetention); err != nil {
		return err
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{name: "remote_host.migrations_dir", value: profile.RemoteHost.MigrationsDir},
		{name: "remote_host.ca_cert_path", value: profile.RemoteHost.CACertPath},
		{name: "remote_host.server_cert_path", value: profile.RemoteHost.ServerCertPath},
		{name: "remote_host.server_key_path", value: profile.RemoteHost.ServerKeyPath},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%s is required", field.name)
		}
	}

	return nil
}

func parseDurationField(name, raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("%s is required", name)
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid duration: %w", name, err)
	}
	if duration <= 0 {
		return 0, fmt.Errorf("%s must be > 0", name)
	}
	return duration, nil
}
