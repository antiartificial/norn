// Package labbootstrap verifies disposable local rehearsal bundles only.
// The manifest must come from the test coordinator, never from the bundle.
package labbootstrap

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type Manifest struct {
	Run     string
	Digests map[string][sha256.Size]byte
}

var required = map[string]os.FileMode{
	"validator": 0700, "requirements.lock": 0600, "db-companion": 0700,
	"private/database-ca.pem": 0600, "private/runner-route": 0600,
	"private/ssh-closure": 0600, "private/callback": 0600,
}

// Verify checks an immutable local staging directory, without executing its contents.
func Verify(dir, secretDir, run string, m Manifest) error {
	if run == "" || run != m.Run || !filepath.IsAbs(dir) || secretDir != filepath.Join(dir, "private") || len(m.Digests) != len(required) {
		return fmt.Errorf("check run, manifest and SECRET_DIR")
	}
	for _, d := range []string{dir, secretDir} {
		info, err := os.Lstat(d)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			return fmt.Errorf("expected a private staging directory")
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for name, mode := range required {
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != mode || info.Size() == 0 || info.Size() > 16<<20 {
			return fmt.Errorf("invalid artifact or permissions: %s", name)
		}
		file, err := root.Open(name)
		if err != nil {
			return err
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(file, info.Size()+1))
		file.Close()
		expected, ok := m.Digests[name]
		if !ok || err != nil || n != info.Size() || [32]byte(h.Sum(nil)) != expected {
			return fmt.Errorf("artifact mismatch: %s", name)
		}
	}
	return nil
}
