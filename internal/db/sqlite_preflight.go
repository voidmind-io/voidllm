package db

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// sqliteFilePath extracts the database file path from a SQLite DSN. It returns
// false for in-memory databases, read-only databases and DSNs it cannot
// interpret, none of which need a writable directory. Query parameters are
// dropped and never returned.
func sqliteFilePath(dsn string) (string, bool) {
	rest, isURI := strings.CutPrefix(dsn, "file:")
	if isURI {
		// SQLite ends a URI path at the first "#"; the fragment is not part
		// of the file name.
		rest, _, _ = strings.Cut(rest, "#")
	}
	path, rawQuery, _ := strings.Cut(rest, "?")
	if rawQuery != "" {
		q, err := url.ParseQuery(rawQuery)
		if err != nil {
			return "", false
		}
		if q.Get("mode") == "memory" || q.Get("mode") == "ro" || q.Get("immutable") == "1" {
			return "", false
		}
	}
	if isURI {
		switch {
		case strings.HasPrefix(path, "//localhost/"):
			path = strings.TrimPrefix(path, "//localhost")
		case strings.HasPrefix(path, "///"):
			path = strings.TrimPrefix(path, "//")
		case strings.HasPrefix(path, "//"):
			return "", false
		}
		unescaped, err := url.PathUnescape(path)
		if err != nil {
			return "", false
		}
		path = unescaped
	}
	if path == "" || path == ":memory:" {
		return "", false
	}
	return path, true
}

// checkSQLiteDir verifies that the directory of the SQLite database file named
// by dsn exists and is writable by this process, by creating and removing a
// temporary file in it. SQLite needs to create the database, journal and WAL
// files there. Nothing is probed when the database file already exists. The returned error names the directory, the process ids, the
// directory owner and mode, and how to fix it. It returns nil for DSNs that do
// not name a writable file location (in-memory, read-only).
func checkSQLiteDir(dsn string) error {
	path, ok := sqliteFilePath(dsn)
	if !ok {
		return nil
	}
	if existing, err := os.Stat(path); err == nil && !existing.IsDir() {
		// The database exists: SQLite decides what it can open and write.
		return nil
	}
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("sqlite data directory %q does not exist: create it or point database.dsn to an existing directory", dir)
		}
		return fmt.Errorf("sqlite data directory %q is not accessible (%s): %w", dir, processIdentity(), err)
	}
	if !info.IsDir() {
		return fmt.Errorf("sqlite data directory %q is not a directory", dir)
	}
	probe, err := os.CreateTemp(dir, ".voidllm-write-check-*")
	if err != nil {
		return fmt.Errorf("sqlite data directory %q is not writable (%s, directory %s): use a named volume or make the directory writable by uid 101: %w",
			dir, processIdentity(), dirIdentity(info), err)
	}
	name := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(name)
	if err := errors.Join(closeErr, removeErr); err != nil {
		return fmt.Errorf("sqlite data directory %q is not usable (%s, directory %s): use a named volume or make the directory writable by uid 101: %w",
			dir, processIdentity(), dirIdentity(info), err)
	}
	return nil
}

// processIdentity describes the user and group ids of this process.
func processIdentity() string {
	return fmt.Sprintf("process uid=%d gid=%d", os.Getuid(), os.Getgid())
}

// dirIdentity describes the owner and mode of a directory.
func dirIdentity(info os.FileInfo) string {
	uid, gid, ok := fileOwner(info)
	if !ok {
		return fmt.Sprintf("mode=%s", info.Mode())
	}
	return fmt.Sprintf("owner uid=%d gid=%d mode=%s", uid, gid, info.Mode())
}

// SQLiteFilePath extracts the database file path from a SQLite DSN, using the
// same parsing as the startup preflight (file: URIs, query and fragment). It
// returns false for in-memory and read-only databases and for DSNs it cannot
// interpret.
func SQLiteFilePath(dsn string) (string, bool) {
	return sqliteFilePath(dsn)
}
