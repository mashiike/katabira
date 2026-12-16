package katabira

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// memRunStore is a runStore in memory, registered under mem:// by
// useMemRunStore.
type memRunStore struct {
	loc     runStoreLocation
	mu      sync.Mutex
	objects map[string][]byte
}

func (s *memRunStore) String() string { return s.loc.uri }

func (s *memRunStore) put(_ context.Context, runID, name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[s.loc.key(runID, name)] = slices.Clone(data)
	return nil
}

func (s *memRunStore) get(_ context.Context, runID, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[s.loc.key(runID, name)]
	if !ok {
		return nil, errRecordNotExist(s, runID, name)
	}
	return slices.Clone(data), nil
}

func (s *memRunStore) list(_ context.Context, runID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := s.loc.key(runID, "")
	var names []string
	for key := range s.objects {
		if name, ok := strings.CutPrefix(key, prefix); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func (s *memRunStore) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.objects))
}

// useMemRunStore registers mem:// for the test. Every open of the same bucket
// returns the same store, as two instances share one bucket.
func useMemRunStore(t *testing.T) map[string]*memRunStore {
	t.Helper()
	buckets := map[string]*memRunStore{}
	var mu sync.Mutex
	runStoreDrivers["mem"] = runStoreDriver{open: func(_ context.Context, loc runStoreLocation) (runStore, error) {
		mu.Lock()
		defer mu.Unlock()
		if s, ok := buckets[loc.bucket]; ok {
			return &memRunStore{loc: loc, objects: s.objects}, nil
		}
		s := &memRunStore{loc: loc, objects: map[string][]byte{}}
		buckets[loc.bucket] = s
		return s, nil
	}}
	t.Cleanup(func() { delete(runStoreDrivers, "mem") })
	return buckets
}

func TestParseRunStoreURI(t *testing.T) {
	for _, tc := range []struct {
		uri, bucket, prefix, wantErr string
	}{
		{uri: "s3://bucket/katabira/runs/", bucket: "bucket", prefix: "katabira/runs"},
		{uri: "s3://bucket", bucket: "bucket"},
		{uri: "s3://bucket/p?region=ap-northeast-1&endpoint=http://localhost:4566&use_path_style=true", bucket: "bucket", prefix: "p"},
		{uri: "gs://bucket/runs", bucket: "bucket", prefix: "runs"},
		{uri: "gcs://bucket/runs", wantErr: "s3:// or gs://"},
		{uri: "file:///tmp/runs", wantErr: "s3:// or gs://"},
		{uri: "s3:///runs", wantErr: "<bucket>/<prefix>"},
		{uri: "s3://bucket/a/../b", wantErr: "segment"},
		{uri: "s3://bucket/a//b", wantErr: "segment"},
		{uri: "s3://bucket/p?acl=public", wantErr: "unknown query parameter"},
		{uri: "gs://bucket/p?region=x", wantErr: "takes no query"},
	} {
		loc, err := parseRunStoreURI(tc.uri)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: err = %v, want %q", tc.uri, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.uri, err)
			continue
		}
		if loc.bucket != tc.bucket || loc.prefix != tc.prefix {
			t.Errorf("%s: bucket %q prefix %q", tc.uri, loc.bucket, loc.prefix)
		}
	}
	loc, _ := parseRunStoreURI("s3://bucket")
	if got := loc.key("run", "nodes/a/result.json"); got != "run/nodes/a/result.json" {
		t.Errorf("key without prefix = %q", got)
	}
	loc, _ = parseRunStoreURI("s3://bucket/p/q/")
	if got := loc.key("run", "input.txt"); got != "p/q/run/input.txt" {
		t.Errorf("key with prefix = %q", got)
	}
}

func TestProjectConfigRunStoreRendersEnv(t *testing.T) {
	t.Setenv("KATABIRA_TEST_RUN_STORE", "s3://bucket/runs")
	cfg, err := parseProjectConfig([]byte("config-version: v0\nrun:\n  store: \"{{ env('KATABIRA_TEST_RUN_STORE', '') }}\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Run.Store != "s3://bucket/runs" {
		t.Fatalf("run.store = %q", cfg.Run.Store)
	}
	t.Setenv("KATABIRA_TEST_RUN_STORE", "")
	cfg, err = parseProjectConfig([]byte("config-version: v0\nrun:\n  store: \"{{ env('KATABIRA_TEST_RUN_STORE', '') }}\"\n"))
	if err != nil || cfg.Run.Store != "" {
		t.Fatalf("empty run.store = %q, %v", cfg.Run.Store, err)
	}
	if _, err := parseProjectConfig([]byte("config-version: v0\nrun:\n  store: gcs://bucket\n")); err == nil {
		t.Fatal("gcs:// was accepted")
	}
	cfg, err = parseProjectConfig([]byte("config-version: v0\nrun:\n  store: path/to/run\n"))
	if err != nil || cfg.Run.Store != "path/to/run" {
		t.Fatalf("local run.store = %q, %v", cfg.Run.Store, err)
	}
}

func TestRunStoreKeepsRecordsAndResumesFromStore(t *testing.T) {
	buckets := useMemRunStore(t)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nrun:\n  store: mem://bucket/katabira/runs\n",
		"nodes/a.sh":   "printf '{\"status\":\"success\",\"output\":{\"value\":1}}' > \"$KATABIRA_RESULT_FILE\"\n",
		"nodes/b.sh":   "# {{ ref('a') }}\nexit 1\n",
	})
	var output strings.Builder
	if err := runProject(t.Context(), project, strings.NewReader("request"), &output); err == nil {
		t.Fatal("initial run unexpectedly succeeded")
	}
	runsDir := filepath.Join(project, ".katabira", "runs")
	runs, err := os.ReadDir(runsDir)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	id := runs[0].Name()
	keys := buckets["bucket"].keys()
	for _, name := range []string{"input.txt", "selection.json", "state.json", "nodes/a/result.json", "nodes/a/rendered.sh", "nodes/a/trace.log", "nodes/b/result.json"} {
		if !slices.Contains(keys, "katabira/runs/"+id+"/"+name) {
			t.Errorf("store lacks %s: %v", name, keys)
		}
	}
	stored, err := buckets["bucket"].get(t.Context(), id, "state.json")
	if err != nil {
		t.Fatal(err)
	}
	local, err := os.ReadFile(filepath.Join(runsDir, id, "state.json"))
	if err != nil || string(stored) != string(local) {
		t.Fatalf("stored state.json %s differs from local %s (%v)", stored, local, err)
	}

	// The local run directory is gone, as on another Lambda execution
	// environment; --resume reads the run back from the store.
	if err := os.RemoveAll(runsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "nodes", "b.sh"), []byte("# {{ ref('a') }}\nprintf '{\"status\":\"success\",\"output\":{\"value\":2}}' > \"$KATABIRA_RESULT_FILE\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := runProjectWithResume(t.Context(), project, strings.NewReader(""), &output, id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "a: reused") || !strings.Contains(output.String(), "b: success") {
		t.Fatalf("resume output: %s", output.String())
	}
	stored, err = buckets["bucket"].get(t.Context(), id, "nodes/b/result.json")
	if err != nil || !strings.Contains(string(stored), `"success"`) {
		t.Fatalf("stored result of b = %s, %v", stored, err)
	}
}

func TestSettledRunStatusReadsStore(t *testing.T) {
	useMemRunStore(t)
	store, err := openRunStore(t.Context(), "mem://bucket")
	if err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(t.TempDir(), "20260101T000000Z-0011223344556677")
	if status, err := settledRunStatus(t.Context(), store, runDir); err != nil || status != "" {
		t.Fatalf("unknown run: %q, %v", status, err)
	}
	id := runIDFromDir(runDir)
	if err := store.put(t.Context(), id, "selection.json", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.put(t.Context(), id, "run.json", []byte(`{"status":"success"}`)); err != nil {
		t.Fatal(err)
	}
	// Another instance finished the run; this instance has no local copy.
	if status, err := settledRunStatus(t.Context(), store, runDir); err != nil || status != "success" {
		t.Fatalf("settled run: %q, %v", status, err)
	}
}

func TestFetchRunRecordsRejectsEscapingNames(t *testing.T) {
	useMemRunStore(t)
	store, err := openRunStore(t.Context(), "mem://bucket")
	if err != nil {
		t.Fatal(err)
	}
	id := "20260101T000000Z-0011223344556677"
	if err := store.put(t.Context(), id, "../escape", []byte("x")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := fetchRunRecords(t.Context(), store, filepath.Join(dir, id)); err == nil {
		t.Fatal("fetch accepted a name outside the run")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); !os.IsNotExist(err) {
		t.Fatalf("escape was written: %v", err)
	}
}

// TestRunStoreDriverContract checks a real driver against the store named by
// KATABIRA_TEST_RUN_STORE, such as an S3 or Cloud Storage emulator:
//
//	KATABIRA_TEST_RUN_STORE='s3://bucket/p?endpoint=http://127.0.0.1:5000&use_path_style=true&region=us-east-1'
//	STORAGE_EMULATOR_HOST=127.0.0.1:4443 KATABIRA_TEST_RUN_STORE=gs://bucket/p
func TestRunStoreDriverContract(t *testing.T) {
	uri := os.Getenv("KATABIRA_TEST_RUN_STORE")
	if uri == "" {
		t.Skip("KATABIRA_TEST_RUN_STORE is not set")
	}
	store, err := openRunStore(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	id, err := newRunID()
	if err != nil {
		t.Fatal(err)
	}
	if names, err := store.list(t.Context(), id); err != nil || len(names) != 0 {
		t.Fatalf("list of a new run = %v, %v", names, err)
	}
	if _, err := store.get(t.Context(), id, "run.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("get of a missing record = %v, want fs.ErrNotExist", err)
	}
	records := map[string]string{"input.txt": "入力", "run.json": `{"status":"accepted"}`, "nodes/a/result.json": `{}`}
	for name, data := range records {
		if err := store.put(t.Context(), id, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.put(t.Context(), id, "run.json", []byte(`{"status":"success"}`)); err != nil {
		t.Fatal(err)
	}
	records["run.json"] = `{"status":"success"}`
	names, err := store.list(t.Context(), id)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, slices.Sorted(maps.Keys(records))) {
		t.Fatalf("list = %v, %v", names, err)
	}
	runDir := filepath.Join(t.TempDir(), id)
	if found, err := fetchRunRecords(t.Context(), store, runDir); err != nil || !found {
		t.Fatalf("fetch = %v, %v", found, err)
	}
	for name, want := range records {
		got, err := os.ReadFile(filepath.Join(runDir, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestWebhookRunRecordsReachStore(t *testing.T) {
	buckets := useMemRunStore(t)
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nrun:\n  store: mem://bucket/runs\nendpoints:\n  - path: /run\n    auth: {type: none}\n    response: {content-type: text/plain, body: '{{ run_id }}'}\n",
		"nodes/a.sh":   "printf '{\"status\":\"success\",\"output\":\"a\"}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(context.Background(), server, &work, newInMemorySubmitter(context.Background(), server, &work))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/run", strings.NewReader("hello")))
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", w.Code, w.Body.String())
	}
	work.Wait()
	id := w.Body.String()
	store := buckets["bucket"]
	for _, name := range []string{"input.txt", "selection.json", "state.json", "nodes/a/result.json"} {
		if _, err := store.get(t.Context(), id, name); err != nil {
			t.Errorf("store lacks %s: %v", name, err)
		}
	}
	data, err := store.get(t.Context(), id, "run.json")
	if err != nil || !strings.Contains(string(data), `"status": "success"`) {
		t.Fatalf("stored run.json = %s, %v", data, err)
	}
}

func TestRunStoreLocalPathHoldsRuns(t *testing.T) {
	t.Setenv("KATABIRA_RUNS_DIR", filepath.Join(t.TempDir(), "ignored"))
	project := writeProject(t, map[string]string{
		"katabira.yml": "config-version: v0\nname: test\nrun:\n  store: path/to/run\n",
		"nodes/a.sh":   "printf '{\"status\":\"success\",\"output\":1}' > \"$KATABIRA_RESULT_FILE\"\n",
	})
	if got, want := runArtifactsDirectory(project), filepath.Join(project, "path", "to", "run"); got != want {
		t.Fatalf("runs directory = %q, want %q", got, want)
	}
	if err := runProject(t.Context(), project, strings.NewReader("request"), io.Discard); err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadDir(filepath.Join(project, "path", "to", "run"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	if _, err := os.Stat(filepath.Join(project, "path", "to", "run", runs[0].Name(), "nodes", "a", "result.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(os.Getenv("KATABIRA_RUNS_DIR")); !os.IsNotExist(err) {
		t.Fatalf("KATABIRA_RUNS_DIR was used: %v", err)
	}
	var out strings.Builder
	if err := cleanProject(project, false, &out); err != nil {
		t.Fatal(err)
	}
	if runs, err := os.ReadDir(filepath.Join(project, "path", "to", "run")); err != nil || len(runs) != 0 {
		t.Fatalf("after clean: %v, %v (%s)", runs, err, out.String())
	}
	abs := filepath.Join(t.TempDir(), "runs")
	if err := os.WriteFile(filepath.Join(project, "katabira.yml"), []byte("config-version: v0\nname: test\nrun:\n  store: "+abs+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := runArtifactsDirectory(project); got != abs {
		t.Fatalf("absolute runs directory = %q, want %q", got, abs)
	}
}
