package builder

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveAndLoadProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")

	profile := DefaultProfile()
	profile.Name = "custom"
	profile.Agent.ControlPlaneAddress = "cp.example.com:8443"

	if err := SaveProfile(path, profile); err != nil {
		t.Fatalf("save profile: %v", err)
	}

	loaded, err := LoadProfile(path)
	if err != nil {
		t.Fatalf("load profile: %v", err)
	}
	if loaded.Name != "custom" {
		t.Fatalf("expected name custom, got %s", loaded.Name)
	}
	if loaded.Agent.ControlPlaneAddress != "cp.example.com:8443" {
		t.Fatalf("unexpected control plane address: %s", loaded.Agent.ControlPlaneAddress)
	}
}

func TestLoadProfileAppliesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "minimal.json")
	payload := []byte(`{"name":"minimal"}`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}

	loaded, err := LoadProfile(path)
	if err != nil {
		t.Fatalf("load profile: %v", err)
	}
	if loaded.Agent.ControlPlaneAddress == "" {
		t.Fatal("expected default agent control plane address")
	}
	if loaded.RemoteHost.DatabaseURL == "" {
		t.Fatal("expected default database URL")
	}
}
