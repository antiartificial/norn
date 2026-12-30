package labbootstrap

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func TestRunnerBundle(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "private")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(dir, 0700))
	must(os.Mkdir(secret, 0700))
	m := Manifest{"local", map[string][32]byte{}}
	for name, mode := range required {
		data := []byte("fixture-only/" + name)
		m.Digests[name] = sha256.Sum256(data)
		must(os.WriteFile(filepath.Join(dir, name), data, mode))
	}
	must(Verify(dir, secret, m.Run, m))
	if Verify(dir, "", m.Run, m) == nil || Verify(dir, secret, "another", m) == nil {
		t.Fatal("missing SECRET_DIR or wrong run accepted")
	}
	for name, mode := range required {
		path := filepath.Join(dir, name)
		reject := func() {
			t.Helper()
			if Verify(dir, secret, m.Run, m) == nil {
				t.Fatal("accepted broken", name)
			}
		}
		must(os.Chmod(path, 0644))
		reject()
		must(os.Remove(path))
		reject()
		must(os.Symlink("absent", path))
		reject()
		must(os.Remove(path))
		must(os.WriteFile(path, []byte("wrong"), mode))
		reject()
		must(os.WriteFile(path, []byte("fixture-only/"+name), mode))
		must(Verify(dir, secret, m.Run, m))
	}
}
