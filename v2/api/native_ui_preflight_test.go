package main

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// This only decides whether to attempt an opt-in local UI test. It is not an
// authentication or security decision, and an unlocked screen does not prove
// that macOS UI automation is available.
func nativeUIConsoleLocked(output string) (bool, error) {
	found, locked := false, false
	for _, line := range strings.Split(output, "\n") {
		switch strings.TrimSpace(line) {
		case `"IOConsoleLocked" = Yes`:
			if found {
				return false, errors.New("ambiguous console lock state")
			}
			found, locked = true, true
		case `"IOConsoleLocked" = No`:
			if found {
				return false, errors.New("ambiguous console lock state")
			}
			found = true
		}
	}
	if !found {
		return false, errors.New("console lock state unavailable")
	}
	return locked, nil
}

func requireUnlockedNativeUITestSession() error {
	if runtime.GOOS != "darwin" {
		return errors.New("native UI qualification requires macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-n", "Root", "-d", "1").Output()
	if err != nil {
		return errors.New("native UI qualification could not inspect the console lock state")
	}
	locked, err := nativeUIConsoleLocked(string(out))
	if err != nil {
		return err
	}
	if locked {
		return errors.New("native UI qualification requires an unlocked Mac session")
	}
	return nil
}

func TestNativeUIConsoleLocked(t *testing.T) {
	for _, tc := range []struct {
		input  string
		locked bool
		bad    bool
	}{
		{`  "IOConsoleLocked" = Yes`, true, false},
		{`  "IOConsoleLocked" = No`, false, false},
		{"", false, true},
		{`"IOConsoleLocked" = Maybe`, false, true},
		{"\"IOConsoleLocked\" = Yes\n\"IOConsoleLocked\" = No", false, true},
	} {
		locked, err := nativeUIConsoleLocked(tc.input)
		if (err != nil) != tc.bad || (!tc.bad && locked != tc.locked) {
			t.Errorf("nativeUIConsoleLocked(%q) = %v, %v", tc.input, locked, err)
		}
	}
}
