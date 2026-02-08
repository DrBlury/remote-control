package builder

import "testing"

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
