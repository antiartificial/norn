// Package launchfixture supplies a trusted repository fixture for disposable
// guided-launch execution tests.
package launchfixture

import (
	"embed"
	"fmt"
)

// fixtureFiles is kept private so callers can only obtain the supported,
// shape-specific repository layouts through Files.
//
//go:embed testdata/*
var fixtureFiles embed.FS

// Files returns a fresh copy of the repository files for shape. Supported
// shapes are endpoint, worker, and combined.
func Files(shape string) (map[string][]byte, error) {
	var dockerfile, procfile string
	includeWorker := false
	switch shape {
	case "endpoint":
		dockerfile = "testdata/Dockerfile.endpoint"
		procfile = "testdata/Procfile.endpoint"
	case "worker":
		dockerfile = "testdata/Dockerfile.worker"
		procfile = "testdata/Procfile.worker"
		includeWorker = true
	case "combined":
		dockerfile = "testdata/Dockerfile.endpoint"
		procfile = "testdata/Procfile.combined"
		includeWorker = true
	default:
		return nil, fmt.Errorf("unsupported launch fixture shape %q", shape)
	}

	paths := map[string]string{
		"main.go":    "testdata/main.go",
		"Dockerfile": dockerfile,
		"Procfile":   procfile,
	}
	if includeWorker {
		paths["worker.go"] = "testdata/worker.go"
	}

	files := make(map[string][]byte, len(paths))
	for name, embeddedPath := range paths {
		data, err := fixtureFiles.ReadFile(embeddedPath)
		if err != nil {
			return nil, fmt.Errorf("read embedded launch fixture %s: %w", embeddedPath, err)
		}
		files[name] = append([]byte(nil), data...)
	}
	return files, nil
}
