package builder

import (
	"os"
	"path/filepath"
	"strings"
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

func TestLoadProfileRetainsExplicitZeroReconnectJitter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	payload := []byte(`{
		"name":"zero-jitter",
		"agent":{"reconnect_jitter":0}
	}`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}

	loaded, err := LoadProfile(path)
	if err != nil {
		t.Fatalf("load profile: %v", err)
	}
	if loaded.Agent.ReconnectJitter != 0 {
		t.Fatalf("expected reconnect jitter to remain 0, got %v", loaded.Agent.ReconnectJitter)
	}
}

func TestLoadProfileRejectsInvalidDuration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "invalid-duration.json")
	payload := []byte(`{
		"name":"invalid",
		"agent":{"heartbeat_interval":"not-a-duration"}
	}`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}

	_, err := LoadProfile(path)
	if err == nil {
		t.Fatal("expected load error for invalid duration")
	}
	if !strings.Contains(err.Error(), "agent.heartbeat_interval") {
		t.Fatalf("expected clear field error, got %v", err)
	}
}

func TestLoadProfileRejectsInvalidDatabaseURL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "invalid-db-url.json")
	payload := []byte(`{
		"name":"invalid-db",
		"remote_host":{"database_url":"not-a-url"}
	}`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}

	_, err := LoadProfile(path)
	if err == nil {
		t.Fatal("expected load error for invalid database URL")
	}
	if !strings.Contains(err.Error(), "remote_host.database_url") {
		t.Fatalf("expected clear field error, got %v", err)
	}
}
