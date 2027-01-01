package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDeployInfraSpecYAMLReadsFilesystemSpec(t *testing.T) {
	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	// No infraspec.yaml in cwd returns empty without error on auto-detect.
	yamlText, used, err := resolveDeployInfraSpecYAML("", true)
	if err != nil || yamlText != "" || used != "" {
		t.Fatalf("expected empty auto-detect, got yaml=%q used=%q err=%v", yamlText, used, err)
	}

	// Writing infraspec.yaml in cwd is auto-detected when --image is used.
	want := "name: orders\ndeploy: true\n"
	if err := os.WriteFile(filepath.Join(dir, "infraspec.yaml"), []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	yamlText, used, err = resolveDeployInfraSpecYAML("", true)
	if err != nil || yamlText != want || used != "infraspec.yaml" {
		t.Fatalf("auto-detect got yaml=%q used=%q err=%v", yamlText, used, err)
	}

	// Explicit --spec missing file fails closed.
	if _, _, err := resolveDeployInfraSpecYAML(filepath.Join(dir, "missing.yaml"), true); err == nil {
		t.Fatal("expected error for missing explicit --spec path")
	}
}
