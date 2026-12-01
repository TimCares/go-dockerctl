package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TimCares/go-dockerctl/internal/config"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dockerctl.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigRejectsUnknownFields(t *testing.T) {
	path := writeConfig(t, `
apiVersion: 1
name: demo
envs: [dev]
namespaces:
  - name: app
    path: elsewhere
`)
	_, err := config.LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatalf("expected unknown field error for path, got %v", err)
	}
}

func TestLoadConfigRejectsDockerComposeFile(t *testing.T) {
	path := writeConfig(t, `
apiVersion: 1
name: demo
envs: [dev]
namespaces:
  - name: app
    dockerComposeFile: compose.yaml
`)
	_, err := config.LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "dockerComposeFile") {
		t.Fatalf("expected unknown field error for dockerComposeFile, got %v", err)
	}
}

func TestLoadConfigAcceptsExampleShape(t *testing.T) {
	path := writeConfig(t, `
apiVersion: 1
name: demo
envs: [dev, prod]
namespaces:
  - name: app
  - name: other
    envs: [dev]
`)
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}
