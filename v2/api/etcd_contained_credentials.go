package main

import (
	"errors"
	"io"
	"norn/v2/api/config"
	"norn/v2/api/startup"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

var errLocalCredentials = errors.New("isolated API requires a private credential directory with only api-token, audit-key and receipt")

// Only the installer receives the full bundle. Runtime signing keys remain
// process-local and are never exported into the environment.
func loadLocalReviewCredentials(cfg *config.Config, b startup.ControlBackendConfig, dir string) error {
	if cfg == nil {
		return errLocalCredentials
	}
	if !cfg.FleetContainedReviewVerifierEnabled {
		if dir == "/run/credentials/norn-contained-api.service" {
			return errLocalCredentials
		}
		return nil
	}
	if cfg.APIToken != "" || cfg.AuditSigningKey != "" || len(cfg.AuditPreviousSigningKeys) != 0 || os.Getenv("NORN_LOCAL_REVIEW_RECEIPT") != "" || os.Getenv("NORN_LOCAL_REVIEW_BUNDLE") != "" || !filepath.IsAbs(dir) {
		return errLocalCredentials
	}
	base := *cfg
	base.FleetContainedReviewVerifierEnabled = false
	base.FleetContainedReviewPublicKey = ""

	if !localReviewTransport(&base, b) || cfg.BindAddr != "127.0.0.1" || cfg.FleetGitHubRepository != "" || cfg.FleetEtcdExecutorEnabled {
		return errLocalCredentials
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return errLocalCredentials
	}
	systemd := dir == "/run/credentials/norn-contained-api.service"
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || (!systemd && (info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()))) {
		return errLocalCredentials
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		return errLocalCredentials
	}
	values := map[string]string{}
	for _, name := range []string{"api-token", "audit-key", "receipt"} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return errLocalCredentials
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() > 512 {
			f.Close()
			return errLocalCredentials
		}
		metadata := st.Sys().(*syscall.Stat_t)
		private := metadata.Uid == uint32(os.Geteuid()) && st.Mode().Perm()&0077 == 0
		mounted := systemd && metadata.Uid == 0 && st.Mode().Perm()&^0440 == 0
		if metadata.Nlink != 1 || (!private && !mounted) {
			f.Close()
			return errLocalCredentials
		}
		raw, err := io.ReadAll(io.LimitReader(f, 513))
		f.Close()
		if err != nil || len(raw) > 512 {
			return errLocalCredentials
		}
		if name == "receipt" {
			continue
		}
		value := strings.TrimSuffix(string(raw), "\n")
		if len(value) < 32 || strings.ContainsAny(value, "\r\n\x00") || strings.TrimSpace(value) != value {
			return errLocalCredentials
		}
		values[name] = value
	}
	if values["api-token"] == values["audit-key"] {
		return errLocalCredentials
	}
	cfg.APIToken = values["api-token"]
	cfg.AuditSigningKey = values["audit-key"]
	return nil
}
