package builder

import (
	"strings"
	"testing"
)

func TestBinaryNameAddsWindowsExtension(t *testing.T) {
	got := BinaryName("remote-controller-agent", "windows")
	if got != "remote-controller-agent.exe" {
		t.Fatalf("expected .exe suffix, got %q", got)
	}
}

func TestBinaryNameDoesNotDoubleAppendWindowsExtension(t *testing.T) {
	got := BinaryName("control-plane.exe", "windows")
	if got != "control-plane.exe" {
		t.Fatalf("unexpected binary name %q", got)
	}
}

func TestBinaryNameLeavesNonWindowsUnchanged(t *testing.T) {
	got := BinaryName("control-plane", "linux")
	if got != "control-plane" {
		t.Fatalf("unexpected binary name %q", got)
	}
}

func TestRustTargetMapsGoPlatforms(t *testing.T) {
	cases := map[[2]string]string{
		{"linux", "amd64"}:   "x86_64-unknown-linux-gnu",
		{"darwin", "arm64"}:  "aarch64-apple-darwin",
		{"windows", "amd64"}: "x86_64-pc-windows-msvc",
	}
	for platform, want := range cases {
		got, err := RustTarget(BuildProfile{GOOS: platform[0], GOARCH: platform[1]})
		if err != nil || got != want {
			t.Fatalf("%v: got %q, %v; want %q", platform, got, err, want)
		}
	}
	if got, _ := RustTarget(BuildProfile{GOOS: "linux", GOARCH: "amd64", RustTarget: "x86_64-unknown-linux-musl"}); got != "x86_64-unknown-linux-musl" {
		t.Fatalf("override ignored: %q", got)
	}
	if _, err := RustTarget(BuildProfile{GOOS: "plan9", GOARCH: "386"}); err == nil {
		t.Fatal("expected an error for an unmapped platform")
	}
}

func TestAgentBuildEnvBakesProfileDefaults(t *testing.T) {
	profile := DefaultProfile()
	profile.Agent.ControlPlaneAddress = "cp.example.com:8443"
	profile.Agent.ReconnectJitter = 0
	env := strings.Join(AgentBuildEnv(profile), "\n")
	for _, want := range []string{"RC_DEFAULT_CONTROL_PLANE_ADDR=cp.example.com:8443", "RC_DEFAULT_RECONNECT_JITTER=0"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %q in\n%s", want, env)
		}
	}
}

func TestDisablingDesktopCompilesItOut(t *testing.T) {
	profile := DefaultProfile()
	args := strings.Join(AgentCargoArgs(profile, "x86_64-unknown-linux-gnu"), " ")
	if strings.Contains(args, "--no-default-features") {
		t.Fatalf("desktop is built by default: %s", args)
	}

	profile.Agent.DisabledFeatures = []string{"terminal", "desktop"}
	args = strings.Join(AgentCargoArgs(profile, "x86_64-unknown-linux-gnu"), " ")
	if !strings.Contains(args, "--no-default-features") {
		t.Fatalf("desktop should be compiled out: %s", args)
	}
	if env := strings.Join(AgentBuildEnv(profile), "\n"); !strings.Contains(env, "RC_DEFAULT_DISABLED_FEATURES=terminal,desktop") {
		t.Fatalf("disabled features not baked in:\n%s", env)
	}
}

func TestValidateRejectsUnknownDisabledFeatures(t *testing.T) {
	profile := DefaultProfile()
	profile.Agent.DisabledFeatures = []string{"telepathy"}
	if err := validateProfile(profile); err == nil || !strings.Contains(err.Error(), "telepathy") {
		t.Fatalf("expected an unknown feature error, got %v", err)
	}
}
