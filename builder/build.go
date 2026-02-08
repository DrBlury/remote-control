package builder

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func BinaryName(base, goos string) string {
	if strings.EqualFold(goos, "windows") && !strings.HasSuffix(strings.ToLower(base), ".exe") {
		return base + ".exe"
	}
	return base
}

func BuildAgentBinary(ctx context.Context, repoRoot string, profile Profile, outputPath string) error {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	ldflags := strings.Join([]string{
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultControlPlaneAddress=%s", profile.Agent.ControlPlaneAddress),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultAgentVersion=%s", profile.Agent.AgentVersion),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultAPIVersion=%s", profile.Agent.APIVersion),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultHeartbeatInterval=%s", profile.Agent.HeartbeatInterval),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultReconnectBase=%s", profile.Agent.ReconnectBase),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultReconnectMax=%s", profile.Agent.ReconnectMax),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultReconnectJitter=%s", strconv.FormatFloat(profile.Agent.ReconnectJitter, 'f', -1, 64)),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultCheckpointPath=%s", profile.Agent.CheckpointPath),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultCACertPath=%s", profile.Agent.CACertPath),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultAgentCertPath=%s", profile.Agent.CertPath),
		fmt.Sprintf("-X github.com/drblury/remote-controller/agent/internal/config.defaultAgentKeyPath=%s", profile.Agent.KeyPath),
	}, " ")

	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", ldflags, "-o", outputPath, "./agent/cmd/agent")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"GOOS="+profile.Build.GOOS,
		"GOARCH="+profile.Build.GOARCH,
		"CGO_ENABLED=0",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build agent binary: %w\n%s", err, string(output))
	}
	return nil
}

func BuildRemoteHostBinary(ctx context.Context, repoRoot string, profile Profile, outputPath string) error {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	ldflags := strings.Join([]string{
		fmt.Sprintf("-X github.com/drblury/remote-controller/control-plane/cmd/control-plane.defaultListenAddr=%s", profile.RemoteHost.GRPCListen),
		fmt.Sprintf("-X github.com/drblury/remote-controller/control-plane/cmd/control-plane.defaultHTTPListenAddr=%s", profile.RemoteHost.HTTPListen),
		fmt.Sprintf("-X github.com/drblury/remote-controller/control-plane/cmd/control-plane.defaultDatabaseURL=%s", profile.RemoteHost.DatabaseURL),
		fmt.Sprintf("-X github.com/drblury/remote-controller/control-plane/cmd/control-plane.defaultMigrationsDir=%s", profile.RemoteHost.MigrationsDir),
		fmt.Sprintf("-X github.com/drblury/remote-controller/control-plane/cmd/control-plane.defaultOutputRetention=%s", profile.RemoteHost.OutputRetention),
		fmt.Sprintf("-X github.com/drblury/remote-controller/control-plane/cmd/control-plane.defaultDevToken=%s", profile.RemoteHost.DevToken),
	}, " ")

	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", ldflags, "-o", outputPath, "./control-plane/cmd/control-plane")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"GOOS="+profile.Build.GOOS,
		"GOARCH="+profile.Build.GOARCH,
		"CGO_ENABLED=0",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build remote-host binary: %w\n%s", err, string(output))
	}
	return nil
}
