package builder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderArtifactsContainConfiguredValues(t *testing.T) {
	profile := DefaultProfile()
	profile.Agent.ControlPlaneAddress = "custom-host:9443"
	profile.RemoteHost.DatabaseURL = "postgres://custom"

	artifacts := RenderArtifacts(profile)
	agentEnv := artifacts["agent/agent.env"]
	if !strings.Contains(agentEnv, "CONTROL_PLANE_ADDR=custom-host:9443") {
		t.Fatalf("agent env missing custom address: %s", agentEnv)
	}
	remoteEnv := artifacts["remote-host/control-plane.env"]
	if !strings.Contains(remoteEnv, "DATABASE_URL=postgres://custom") {
		t.Fatalf("remote env missing custom database URL: %s", remoteEnv)
	}
}

func TestWriteArtifacts(t *testing.T) {
	dir := t.TempDir()
	artifacts := map[string]string{
		"agent/agent.env":        "A=B\n",
		"agent/install-agent.sh": "#!/usr/bin/env bash\n",
	}

	if err := WriteArtifacts(dir, artifacts); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}

	payload, err := os.ReadFile(filepath.Join(dir, "agent", "agent.env"))
	if err != nil {
		t.Fatalf("read agent env: %v", err)
	}
	if string(payload) != "A=B\n" {
		t.Fatalf("unexpected content: %q", payload)
	}
}

func TestRenderArtifactsIncludesDeploymentBundleForAgentAndRemoteHost(t *testing.T) {
	artifacts := RenderArtifacts(DefaultProfile())

	required := []string{
		"agent/agent.env",
		"agent/remote-controller-agent.service",
		"agent/install-agent.sh",
		"remote-host/control-plane.env",
		"remote-host/remote-controller-control-plane.service",
		"remote-host/install-control-plane.sh",
		"remote-host/docker-compose.override.yml",
	}
	for _, key := range required {
		if _, ok := artifacts[key]; !ok {
			t.Fatalf("missing required artifact %q", key)
		}
	}
}
