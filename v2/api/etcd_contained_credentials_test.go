package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"norn/v2/api/config"
	"norn/v2/api/startup"
)

func TestLocalReviewCredentialBoundary(t *testing.T) {
	t.Setenv("NORN_LOCAL_REVIEW_RECEIPT", "")
	t.Setenv("NORN_LOCAL_REVIEW_BUNDLE", "")
	b := startup.ControlBackendConfig{Backend: startup.BackendEtcd, EtcdPrefix: containedInstallPrefix + uuid.NewString(), EtcdEndpoints: []string{"http://127.0.0.1:21234"}}
	for _, test := range []string{"valid", "shared", "extra", "link", "hardlink", "mode", "inherited", "executor", "previous", "remote", "disabled"} {
		t.Run(test, func(t *testing.T) {
			cfg := config.Config{Profile: "development", Environment: "development", EnvironmentExplicit: true, BindAddr: "127.0.0.1", RequireExplicitAuth: true, FleetContainedReviewVerifierEnabled: true}
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "credentials")
			if err = os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			key := uuid.NewString()
			files := map[string][]byte{"api-token": []byte(key), "audit-key": []byte(uuid.NewString()), "receipt": []byte("test")}
			if test == "shared" {
				files["audit-key"] = files["api-token"]
			}
			if test == "extra" {
				files["operator.token"] = []byte(uuid.NewString())
			}
			if err = syncLocalBundle(dir, files); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "audit-key")
			switch test {
			case "link":
				other := filepath.Join(root, "outside")
				if err = os.Rename(path, other); err == nil {
					err = os.Symlink(other, path)
				}
			case "hardlink":
				err = os.Link(path, filepath.Join(root, "other"))
			case "mode":
				err = os.Chmod(path, 0644)
			case "inherited":
				cfg.APIToken = key
			case "previous":
				cfg.AuditPreviousSigningKeys = []string{uuid.NewString()}
			case "executor":
				cfg.FleetEtcdExecutorEnabled = true
			case "remote":
				cfg.BindAddr = "0.0.0.0"
			case "disabled":
				cfg.FleetContainedReviewVerifierEnabled = false
				dir = "/run/credentials/norn-contained-api.service"
			}
			if err != nil {
				t.Fatal(err)
			}
			before := cfg.APIToken
			err = loadLocalReviewCredentials(&cfg, b, dir)
			if test == "valid" {
				if err != nil || cfg.APIToken != key || cfg.AuditSigningKey != string(files["audit-key"]) {
					t.Fatal("valid keys unavailable")
				}
			} else if err == nil || cfg.APIToken != before || cfg.AuditSigningKey != "" {
				t.Fatal("unsafe or partial credential load")
			}
		})
	}
}
