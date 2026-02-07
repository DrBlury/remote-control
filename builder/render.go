package builder

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func RenderArtifacts(profile Profile) map[string]string {
	agentEnv := strings.Join([]string{
		fmt.Sprintf("CONTROL_PLANE_ADDR=%s", profile.Agent.ControlPlaneAddress),
		fmt.Sprintf("AGENT_ID=%s", profile.Agent.AgentID),
		fmt.Sprintf("AGENT_VERSION=%s", profile.Agent.AgentVersion),
		fmt.Sprintf("API_VERSION=%s", profile.Agent.APIVersion),
		fmt.Sprintf("HEARTBEAT_INTERVAL=%s", profile.Agent.HeartbeatInterval),
		fmt.Sprintf("RECONNECT_BASE=%s", profile.Agent.ReconnectBase),
		fmt.Sprintf("RECONNECT_MAX=%s", profile.Agent.ReconnectMax),
		fmt.Sprintf("RECONNECT_JITTER=%g", profile.Agent.ReconnectJitter),
		fmt.Sprintf("CHECKPOINT_PATH=%s", profile.Agent.CheckpointPath),
		fmt.Sprintf("CA_CERT_FILE=%s", profile.Agent.CACertPath),
		fmt.Sprintf("AGENT_CERT_FILE=%s", profile.Agent.CertPath),
		fmt.Sprintf("AGENT_KEY_FILE=%s", profile.Agent.KeyPath),
	}, "\n") + "\n"

	remoteEnv := strings.Join([]string{
		fmt.Sprintf("CONTROL_PLANE_LISTEN=%s", profile.RemoteHost.GRPCListen),
		fmt.Sprintf("CONTROL_PLANE_HTTP_LISTEN=%s", profile.RemoteHost.HTTPListen),
		fmt.Sprintf("DATABASE_URL=%s", profile.RemoteHost.DatabaseURL),
		fmt.Sprintf("MIGRATIONS_DIR=%s", profile.RemoteHost.MigrationsDir),
		fmt.Sprintf("OUTPUT_RETENTION=%s", profile.RemoteHost.OutputRetention),
		fmt.Sprintf("DEV_OPERATOR_TOKEN=%s", profile.RemoteHost.DevToken),
		fmt.Sprintf("OIDC_ISSUER_URL=%s", profile.RemoteHost.OIDCIssuerURL),
		fmt.Sprintf("OIDC_AUDIENCE=%s", profile.RemoteHost.OIDCAudience),
		fmt.Sprintf("CA_CERT_FILE=%s", profile.RemoteHost.CACertPath),
		fmt.Sprintf("SERVER_CERT_FILE=%s", profile.RemoteHost.ServerCertPath),
		fmt.Sprintf("SERVER_KEY_FILE=%s", profile.RemoteHost.ServerKeyPath),
	}, "\n") + "\n"

	agentService := `[Unit]
Description=Remote Controller Agent
After=network-online.target

[Service]
Type=simple
User=root
EnvironmentFile=/etc/remote-controller/agent.env
ExecStart=/usr/local/bin/remote-controller-agent
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`

	remoteService := `[Unit]
Description=Remote Controller Control Plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=remotecontroller
WorkingDirectory=/opt/remote-controller
EnvironmentFile=/etc/remote-controller/control-plane.env
ExecStart=/usr/local/bin/control-plane
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`

	agentInstall := `#!/usr/bin/env bash
set -euo pipefail

install -d -m 0755 /etc/remote-controller
install -m 0644 agent.env /etc/remote-controller/agent.env
install -m 0644 remote-controller-agent.service /etc/systemd/system/remote-controller-agent.service
systemctl daemon-reload
systemctl enable --now remote-controller-agent
`

	remoteInstall := `#!/usr/bin/env bash
set -euo pipefail

install -d -m 0755 /etc/remote-controller
install -m 0644 control-plane.env /etc/remote-controller/control-plane.env
install -m 0644 remote-controller-control-plane.service /etc/systemd/system/remote-controller-control-plane.service
systemctl daemon-reload
systemctl enable --now remote-controller-control-plane
`

	overrideCompose := fmt.Sprintf(`services:
  control-plane:
    environment:
      CONTROL_PLANE_LISTEN: %q
      CONTROL_PLANE_HTTP_LISTEN: %q
      DATABASE_URL: %q
      OUTPUT_RETENTION: %q
      OIDC_ISSUER_URL: %q
      OIDC_AUDIENCE: %q
`, profile.RemoteHost.GRPCListen, profile.RemoteHost.HTTPListen, profile.RemoteHost.DatabaseURL, profile.RemoteHost.OutputRetention, profile.RemoteHost.OIDCIssuerURL, profile.RemoteHost.OIDCAudience)

	return map[string]string{
		"agent/agent.env":                                     agentEnv,
		"agent/remote-controller-agent.service":               agentService,
		"agent/install-agent.sh":                              agentInstall,
		"remote-host/control-plane.env":                       remoteEnv,
		"remote-host/remote-controller-control-plane.service": remoteService,
		"remote-host/install-control-plane.sh":                remoteInstall,
		"remote-host/docker-compose.override.yml":             overrideCompose,
	}
}

func WriteArtifacts(outDir string, artifacts map[string]string) error {
	for relativePath, content := range artifacts {
		target := filepath.Join(outDir, relativePath)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("create artifact directory: %w", err)
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(relativePath, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(target, []byte(content), mode); err != nil {
			return fmt.Errorf("write artifact %s: %w", relativePath, err)
		}
	}
	return nil
}
