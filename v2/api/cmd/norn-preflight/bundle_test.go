package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestBundleAdmission(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	f := validFixture()
	f.RunnerSHA256 = map[string]string{}
	for _, name := range []string{"validator", "requirements.lock", "db-companion", "private/database-ca.pem", "private/runner-route", "private/ssh-closure", "private/callback"} {
		data := []byte("fixture:" + name)
		mode := os.FileMode(0600)
		if name == "validator" || name == "db-companion" {
			mode = 0700
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, mode); err != nil {
			t.Fatal(err)
		}
		f.RunnerSHA256[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	path := filepath.Join(t.TempDir(), "pins.json")
	check := func(dir string, want int) {
		t.Helper()
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := run([]string{"-evidence", path, "-bundle", dir, "-rehearse"}, &out, &out, testNow)
		var r report
		if code != want || json.Unmarshal(out.Bytes(), &r) != nil || r.LiveActionsAuthorized {
			t.Fatal(code, out.String())
		}
		if want == 0 && (r.Local == nil || r.RunnerBundle != "passed") {
			t.Fatal(out.String())
		}
		if want == 1 && (r.Local != nil || r.RunnerBundle != "failed") {
			t.Fatal(out.String())
		}
	}
	check(dir, 0)
	check("", 1)
	if err := os.Remove(filepath.Join(dir, "private/runner-route")); err != nil {
		t.Fatal(err)
	}
	check(dir, 1)
	f.RunnerSHA256 = nil
	check(dir, 1)
}
