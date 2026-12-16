package katabira

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// runStore keeps the run records of a project outside the machine that runs
// them, so that a run can be read, resumed or recognized as settled after the
// local run directory is gone, such as on another Lambda execution environment
// or Cloud Run instance. Runs still execute in the local run directory; the
// store receives a copy of each record once it is written there.
//
// Names are slash-separated paths relative to the run directory, such as
// input.txt or nodes/a/result.json.
type runStore interface {
	put(ctx context.Context, runID, name string, data []byte) error
	// get returns an error wrapping fs.ErrNotExist when the record is missing.
	get(ctx context.Context, runID, name string) ([]byte, error)
	// list returns the names of every record of runID; none when the run is
	// not in the store.
	list(ctx context.Context, runID string) ([]string, error)
	String() string
}

// runStoreLocation is a parsed run.store URI.
type runStoreLocation struct {
	uri    string
	scheme string
	bucket string
	// prefix is the key prefix without leading or trailing slashes.
	prefix string
	query  url.Values
}

// key returns the object key of name in runID.
func (l runStoreLocation) key(runID, name string) string {
	return strings.TrimPrefix(l.runPrefix(runID)+name, "/")
}

// runPrefix returns the key prefix of every record of runID, ending in "/".
func (l runStoreLocation) runPrefix(runID string) string {
	if l.prefix == "" {
		return runID + "/"
	}
	return l.prefix + "/" + runID + "/"
}

type runStoreDriver struct {
	// queryKeys are the URI query parameters the driver accepts.
	queryKeys []string
	open      func(ctx context.Context, loc runStoreLocation) (runStore, error)
}

// runStoreDrivers maps a run.store URI scheme to its driver.
var runStoreDrivers = map[string]runStoreDriver{
	"s3": {queryKeys: []string{"region", "endpoint", "use_path_style"}, open: openS3RunStore},
	"gs": {open: openGCSRunStore},
}

// parseRunStoreURI checks a run.store value without contacting the store.
func parseRunStoreURI(raw string) (runStoreLocation, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return runStoreLocation{}, fmt.Errorf("run.store: %w", err)
	}
	driver, ok := runStoreDrivers[u.Scheme]
	if !ok {
		return runStoreLocation{}, fmt.Errorf("run.store must be a local directory or a URI starting with s3:// or gs://, got %q", raw)
	}
	if u.Host == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" {
		return runStoreLocation{}, fmt.Errorf("run.store must look like %s://<bucket>/<prefix>, got %q", u.Scheme, raw)
	}
	prefix := strings.Trim(u.Path, "/")
	for _, segment := range strings.Split(prefix, "/") {
		if prefix != "" && (segment == "" || segment == "." || segment == "..") {
			return runStoreLocation{}, fmt.Errorf("run.store prefix %q has an empty, . or .. segment", u.Path)
		}
	}
	query := u.Query()
	for key, values := range query {
		if !slices.Contains(driver.queryKeys, key) {
			if len(driver.queryKeys) == 0 {
				return runStoreLocation{}, fmt.Errorf("run.store: %s:// takes no query parameters, got %q", u.Scheme, key)
			}
			return runStoreLocation{}, fmt.Errorf("run.store: unknown query parameter %q for %s:// (known: %s)", key, u.Scheme, strings.Join(driver.queryKeys, ", "))
		}
		if len(values) != 1 {
			return runStoreLocation{}, fmt.Errorf("run.store: query parameter %q is given more than once", key)
		}
	}
	return runStoreLocation{uri: raw, scheme: u.Scheme, bucket: u.Host, prefix: prefix, query: query}, nil
}

// isRunStoreURI reports whether a run.store value names object storage.
// Any other value is a local directory that holds the runs.
func isRunStoreURI(raw string) bool {
	return strings.Contains(raw, "://")
}

// validateRunStore checks a run.store value: a local directory, or a URI
// that parseRunStoreURI accepts.
func validateRunStore(raw string) error {
	if !isRunStoreURI(raw) {
		return nil
	}
	_, err := parseRunStoreURI(raw)
	return err
}

// localRunStore returns the directory that run.store of project names when
// it is a local path, relative paths being under project. It returns "" when
// run.store is empty, a URI, or katabira.yml cannot be read, which the
// caller reports elsewhere.
func localRunStore(project string) string {
	cfg, err := loadProjectConfig(project)
	if err != nil || cfg.Run.Store == "" || isRunStoreURI(cfg.Run.Store) {
		return ""
	}
	if filepath.IsAbs(cfg.Run.Store) {
		return filepath.Clean(cfg.Run.Store)
	}
	return filepath.Join(project, cfg.Run.Store)
}

// openRunStore returns the object storage raw names, or nil for "" and for a
// local directory, whose runs are written there directly.
func openRunStore(ctx context.Context, raw string) (runStore, error) {
	if raw == "" || !isRunStoreURI(raw) {
		return nil, nil
	}
	loc, err := parseRunStoreURI(raw)
	if err != nil {
		return nil, err
	}
	store, err := runStoreDrivers[loc.scheme].open(ctx, loc)
	if err != nil {
		return nil, fmt.Errorf("open run.store %s: %w", raw, err)
	}
	return store, nil
}

// syncRunRecords copies the named records of runDir to store, in order. It
// does nothing without a store.
func syncRunRecords(ctx context.Context, store runStore, runDir string, names ...string) error {
	if store == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	id := runIDFromDir(runDir)
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(runDir, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("read run record %s: %w", name, err)
		}
		if err := store.put(ctx, id, name, data); err != nil {
			return fmt.Errorf("save run record %s to %s: %w", name, store, err)
		}
	}
	return nil
}

// syncNodeRecords copies every file of node id's directory to store, with
// result.json last, so that a stored result.json means the node's other
// records are stored too.
func syncNodeRecords(ctx context.Context, store runStore, runDir, id string) error {
	if store == nil {
		return nil
	}
	nodeDir := filepath.Join(runDir, "nodes", id)
	var names []string
	err := filepath.WalkDir(nodeDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(runDir, p)
		if err != nil {
			return err
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return fmt.Errorf("list records of node %s: %w", id, err)
	}
	result := path.Join("nodes", id, "result.json")
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case a == result:
			return 1
		case b == result:
			return -1
		}
		return strings.Compare(a, b)
	})
	return syncRunRecords(ctx, store, runDir, names...)
}

// fetchRunRecords copies every record of the run in runDir from store into
// runDir, replacing local copies. found is false when the store has no
// record of the run; the local directory is then left as it is.
func fetchRunRecords(ctx context.Context, store runStore, runDir string) (found bool, err error) {
	if store == nil {
		return false, nil
	}
	id := runIDFromDir(runDir)
	names, err := store.list(ctx, id)
	if err != nil {
		return false, fmt.Errorf("list run %s in %s: %w", id, store, err)
	}
	if len(names) == 0 {
		return false, nil
	}
	root, err := ensureRunRoot(runDir)
	if err != nil {
		return false, err
	}
	defer func() {
		if err := root.Close(); err != nil {
			slog.Warn("close run directory", "run_dir", runDir, "error", err)
		}
	}()
	for _, name := range names {
		if !fs.ValidPath(name) {
			return false, fmt.Errorf("run %s in %s has an invalid record name %q", id, store, name)
		}
		data, err := store.get(ctx, id, name)
		if err != nil {
			return false, fmt.Errorf("read run record %s from %s: %w", name, store, err)
		}
		local := filepath.FromSlash(name)
		if dir := filepath.Dir(local); dir != "." {
			if err := root.MkdirAll(dir, 0700); err != nil {
				return false, err
			}
		}
		if err := root.WriteFile(local, data, 0600); err != nil {
			return false, err
		}
	}
	return true, nil
}

func ensureRunRoot(runDir string) (*os.Root, error) {
	if err := os.MkdirAll(runDir, 0700); err != nil {
		return nil, fmt.Errorf("create run directory: %w", err)
	}
	return os.OpenRoot(runDir)
}

// readRunRecord reads one record of the run in runDir from store, or from
// runDir without a store. A missing record wraps fs.ErrNotExist.
func readRunRecord(ctx context.Context, store runStore, runDir, name string) ([]byte, error) {
	if store == nil {
		return os.ReadFile(filepath.Join(runDir, filepath.FromSlash(name)))
	}
	return store.get(ctx, runIDFromDir(runDir), name)
}

// errRecordNotExist builds the error a store returns for a missing record.
func errRecordNotExist(store runStore, runID, name string) error {
	return fmt.Errorf("%s: run %s has no record %s: %w", store, runID, name, fs.ErrNotExist)
}
