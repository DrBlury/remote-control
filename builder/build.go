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

// rustTargets maps Go's GOOS/GOARCH names to Rust target triples.
var rustTargets = map[string]string{
	"linux/amd64":   "x86_64-unknown-linux-gnu",
	"linux/arm64":   "aarch64-unknown-linux-gnu",
	"darwin/amd64":  "x86_64-apple-darwin",
	"darwin/arm64":  "aarch64-apple-darwin",
	"windows/amd64": "x86_64-pc-windows-msvc",
	"windows/arm64": "aarch64-pc-windows-msvc",
}

// RustTarget returns the Rust target triple for a build profile, honouring an
// explicit build.rust_target override.
func RustTarget(build BuildProfile) (string, error) {
	if strings.TrimSpace(build.RustTarget) != "" {
		return strings.TrimSpace(build.RustTarget), nil
	}
	target, ok := rustTargets[build.GOOS+"/"+build.GOARCH]
	if !ok {
		return "", fmt.Errorf("no Rust target for %s/%s; set build.rust_target", build.GOOS, build.GOARCH)
	}
	return target, nil
}

// AgentBuildEnv returns the compile-time defaults baked into the agent.
func AgentBuildEnv(profile Profile) []string {
	agent := profile.Agent
	return []string{
		"RC_DEFAULT_CONTROL_PLANE_ADDR=" + agent.ControlPlaneAddress,
		"RC_DEFAULT_AGENT_VERSION=" + agent.AgentVersion,
		"RC_DEFAULT_API_VERSION=" + agent.APIVersion,
		"RC_DEFAULT_HEARTBEAT_INTERVAL=" + agent.HeartbeatInterval,
		"RC_DEFAULT_RECONNECT_BASE=" + agent.ReconnectBase,
		"RC_DEFAULT_RECONNECT_MAX=" + agent.ReconnectMax,
		"RC_DEFAULT_RECONNECT_JITTER=" + strconv.FormatFloat(agent.ReconnectJitter, 'f', -1, 64),
		"RC_DEFAULT_CHECKPOINT_PATH=" + agent.CheckpointPath,
		"RC_DEFAULT_CA_CERT_PATH=" + agent.CACertPath,
		"RC_DEFAULT_AGENT_CERT_PATH=" + agent.CertPath,
		"RC_DEFAULT_AGENT_KEY_PATH=" + agent.KeyPath,
		"RC_DEFAULT_DISABLED_FEATURES=" + strings.Join(agent.DisabledFeatures, ","),
	}
}

// agentFeatures is the set of interactive features the agent knows.
var agentFeatures = map[string]bool{"desktop": true, "terminal": true, "files": true}

// AgentCargoArgs returns the cargo build arguments for a profile. Disabling
// "desktop" compiles screen capture and input injection out entirely.
func AgentCargoArgs(profile Profile, target string) []string {
	args := []string{"build", "--release", "--locked", "--target", target}
	for _, feature := range profile.Agent.DisabledFeatures {
		if strings.TrimSpace(feature) == "desktop" {
			args = append(args, "--no-default-features")
			break
		}
	}
	return args
}

// BuildAgentBinary compiles the Rust agent with the profile's defaults baked
// in. Cross-compiling needs the target installed (rustup target add) or a
// cross-compiling cargo such as "cross" or "cargo zigbuild" in $RC_CARGO.
func BuildAgentBinary(ctx context.Context, repoRoot string, profile Profile, outputPath string) error {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	target, err := RustTarget(profile.Build)
	if err != nil {
		return err
	}

	cargo := strings.Fields(os.Getenv("RC_CARGO"))
	if len(cargo) == 0 {
		cargo = []string{"cargo"}
	}
	args := append(cargo[1:], AgentCargoArgs(profile, target)...)
	cmd := exec.CommandContext(ctx, cargo[0], args...)
	cmd.Dir = filepath.Join(repoRoot, "agent")
	cmd.Env = append(os.Environ(), AgentBuildEnv(profile)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build agent binary (%s): %w\n%s", target, err, string(output))
	}

	built := filepath.Join(repoRoot, "agent", "target", target, "release", BinaryName("remote-controller-agent", profile.Build.GOOS))
	if err := copyFile(built, outputPath); err != nil {
		return fmt.Errorf("copy agent binary: %w", err)
	}
	return nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o755)
}

func BuildRemoteHostBinary(ctx context.Context, repoRoot string, profile Profile, outputPath string) error {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	ldflags := strings.Join([]string{
		fmt.Sprintf("-X main.defaultListenAddr=%s", profile.RemoteHost.GRPCListen),
		fmt.Sprintf("-X main.defaultHTTPListenAddr=%s", profile.RemoteHost.HTTPListen),
		fmt.Sprintf("-X main.defaultDatabaseURL=%s", profile.RemoteHost.DatabaseURL),
		fmt.Sprintf("-X main.defaultMigrationsDir=%s", profile.RemoteHost.MigrationsDir),
		fmt.Sprintf("-X main.defaultOutputRetention=%s", profile.RemoteHost.OutputRetention),
		fmt.Sprintf("-X main.defaultDevToken=%s", profile.RemoteHost.DevToken),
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
