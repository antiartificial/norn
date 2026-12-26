package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestContainedStarterCredentialBoundaryRejectsBeforeConnect(t *testing.T) {
	for _, test := range []string{"relative", "extra", "file-mode", "same-password", "short-password", "socket-not-unix", "symlink", "hardlink", "directory-mode", "valid"} {
		t.Run(test, func(t *testing.T) {
			tempRoot := "/tmp"
			if info, err := os.Stat("/private/tmp"); err == nil && info.IsDir() {
				tempRoot = "/private/tmp"
			}
			root, err := os.MkdirTemp(tempRoot, "norn-contained-starter-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(root) })
			root, err = filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "credentials")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			socketDir := filepath.Join(root, "socket")
			if err := os.Mkdir(socketDir, 0700); err != nil {
				t.Fatal(err)
			}
			if test != "socket-not-unix" {
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(socketDir, ".s.PGSQL.5432"), Net: "unix"})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { listener.Close() })
			}
			files := map[string]string{
				"socket":    socketDir,
				"inspector": "inspector-password-00000001",
				"starter":   "starter-password-0000000002",
			}
			for name, value := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0400); err != nil {
					t.Fatal(err)
				}
			}
			switch test {
			case "valid":
				socket, i, s, err := readContainedStarterCredentials(dir)
				if err != nil || socket != socketDir || i != files["inspector"] || s != files["starter"] {
					t.Fatal("valid fixture rejected")
				}
				return
			case "directory-mode":
				if err := os.Chmod(dir, 0750); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(filepath.Join(dir, "starter"), filepath.Join(root, "link")); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := filepath.Join(root, "starter")
				path := filepath.Join(dir, "starter")
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "relative":
				dir = "credentials"
			case "extra":
				if err := os.WriteFile(filepath.Join(dir, "extra"), []byte("x"), 0400); err != nil {
					t.Fatal(err)
				}
			case "file-mode":
				if err := os.Chmod(filepath.Join(dir, "starter"), 0600); err != nil {
					t.Fatal(err)
				}
			case "same-password":
				if err := os.Chmod(filepath.Join(dir, "starter"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "starter"), []byte(files["inspector"]), 0400); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(filepath.Join(dir, "starter"), 0400); err != nil {
					t.Fatal(err)
				}
			case "short-password":
				if err := os.Chmod(filepath.Join(dir, "starter"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "starter"), []byte("too-short"), 0400); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(filepath.Join(dir, "starter"), 0400); err != nil {
					t.Fatal(err)
				}
			}
			socket, inspector, starter, err := readContainedStarterCredentials(dir)
			if err == nil || socket != "" || inspector != "" || starter != "" {
				t.Fatal("unsafe credential boundary accepted")
			}
		})
	}
}
