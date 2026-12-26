package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
)

var errContainedStarterCredentials = errors.New("private contained starter credentials required")

// openContainedStarter opens the two fixed roles from an installed, isolated
// one-shot PostgreSQL 16 starter. It never consults libpq environment defaults.
func openContainedStarter(ctx context.Context, dir string) (inspector, starter *pgx.Conn, err error) {
	socketDir, inspectorPassword, starterPassword, err := readContainedStarterCredentials(dir)
	if err != nil {
		return nil, nil, err
	}

	inspector, err = connectContainedStarter(ctx, socketDir, "inspector", inspectorPassword)
	if err != nil {
		return nil, nil, errors.New("contained starter inspector unavailable")
	}
	starter, err = connectContainedStarter(ctx, socketDir, "starter", starterPassword)
	if err != nil {
		inspector.Close(context.Background())
		return nil, nil, errors.New("contained starter role unavailable")
	}
	for _, conn := range []*pgx.Conn{inspector, starter} {
		var version int
		if scanErr := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); scanErr != nil || version/10000 != 16 {
			starter.Close(context.Background())
			inspector.Close(context.Background())
			return nil, nil, errors.New("contained starter requires PostgreSQL 16")
		}
	}
	return inspector, starter, nil
}

func readContainedStarterCredentials(dir string) (socketDir, inspectorPassword, starterPassword string, err error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", "", "", errContainedStarterCredentials
	}
	real, evalErr := filepath.EvalSymlinks(dir)
	info, statErr := os.Stat(dir)
	if evalErr != nil || statErr != nil || real != dir || !privateOwnedDirectory(info) {
		return "", "", "", errContainedStarterCredentials
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 3 {
		return "", "", "", errContainedStarterCredentials
	}

	values := make(map[string]string, 3)
	for _, name := range []string{"socket", "inspector", "starter"} {
		value, fileErr := readContainedStarterFile(filepath.Join(dir, name))
		if fileErr != nil {
			return "", "", "", errContainedStarterCredentials
		}
		values[name] = value
	}
	if len(values["inspector"]) < 24 || len(values["starter"]) < 24 || values["inspector"] == values["starter"] {
		return "", "", "", errContainedStarterCredentials
	}
	if validateContainedSocketDirectory(values["socket"]) != nil {
		return "", "", "", errContainedStarterCredentials
	}
	return values["socket"], values["inspector"], values["starter"], nil
}

func readContainedStarterFile(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0400 || info.Size() > 4096 {
		return "", errContainedStarterCredentials
	}
	metadata, ok := info.Sys().(*syscall.Stat_t)
	if !ok || metadata.Uid != uint32(os.Geteuid()) || metadata.Nlink != 1 {
		return "", errContainedStarterCredentials
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return "", errContainedStarterCredentials
	}
	value := strings.TrimSuffix(string(raw), "\n")
	if value == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", errContainedStarterCredentials
	}
	return value, nil
}

func privateOwnedDirectory(info os.FileInfo) bool {
	metadata, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0700 && metadata.Uid == uint32(os.Geteuid())
}

func validateContainedSocketDirectory(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errContainedStarterCredentials
	}
	real, err := filepath.EvalSymlinks(dir)
	info, statErr := os.Stat(dir)
	if err != nil || statErr != nil || real != dir || !privateOwnedDirectory(info) || !containedTemporaryPath(dir) {
		return errContainedStarterCredentials
	}
	socket, err := os.Lstat(filepath.Join(dir, ".s.PGSQL.5432"))
	if err != nil || socket.Mode()&os.ModeSocket == 0 {
		return errContainedStarterCredentials
	}
	return nil
}

func containedTemporaryPath(path string) bool {
	for _, root := range []string{"/tmp", "/private/tmp"} {
		if path != root && strings.HasPrefix(path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func connectContainedStarter(ctx context.Context, socketDir, role, password string) (*pgx.Conn, error) {
	for _, setting := range os.Environ() {
		if strings.HasPrefix(setting, "PG") {
			return nil, errContainedStarterCredentials
		}
	}
	config, err := pgx.ParseConfig("host=/tmp port=5432 dbname=postgres user=starter password=placeholder sslmode=disable")
	if err != nil {
		return nil, err
	}
	config.Host = socketDir
	config.Port = 5432
	config.Database = "postgres"
	config.User = role
	config.Password = password
	config.TLSConfig = nil
	config.Fallbacks = nil
	config.RuntimeParams = map[string]string{"application_name": "norn-contained-" + role}
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "unix" || address != filepath.Join(socketDir, ".s.PGSQL.5432") {
			return nil, errContainedStarterCredentials
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	return pgx.ConnectConfig(ctx, config)
}
