package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"

	"norn/v2/api/internal/labbootstrap"
)

// Digest pins belong to the coordinator's evidence, never to the directory
// being checked. The candidate bundle is read only and never executed.
func checkBundle(dir string, f fixture) error {
	if !filepath.IsAbs(dir) || len(f.RunnerSHA256) == 0 {
		return errors.New("missing runner directory or pins")
	}
	m := labbootstrap.Manifest{Run: f.Binding.Run, Digests: make(map[string][sha256.Size]byte)}
	for name, value := range f.RunnerSHA256 {
		b, err := hex.DecodeString(value)
		if err != nil || len(b) != sha256.Size {
			return errors.New("invalid digest")
		}
		m.Digests[name] = [sha256.Size]byte(b)
	}
	return labbootstrap.Verify(dir, filepath.Join(dir, "private"), f.Binding.Run, m)
}
