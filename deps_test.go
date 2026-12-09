package katabira

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type tarEntry struct {
	name     string
	body     string
	typeflag byte
	linkname string
}

func pluginArchive(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typeflag := e.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		header := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: typeflag, Linkname: e.linkname}
		if typeflag == tar.TypeReg {
			header.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fakeRelease is one release of the fake GitHub: its assets and the checksum
// file it publishes for them.
type fakeRelease struct {
	assets            map[string][]byte
	checksums         map[string]string
	checksumsText     string
	omitChecksumsFile bool
}

// fakeGitHub serves releases of acme/<repo> through an API host and asset
// bytes through a separate download host, as GitHub redirects asset downloads
// to another domain.
type fakeGitHub struct {
	t        *testing.T
	api      *httptest.Server
	download *httptest.Server

	mu           sync.Mutex
	releases     map[string]*fakeRelease
	requests     int
	apiAuth      []string
	downloadAuth []string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{t: t, releases: map[string]*fakeRelease{}}
	f.download = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.downloadAuth = append(f.downloadAuth, r.Header.Get("Authorization"))
		repo, version, name := splitFakeAssetPath(strings.TrimPrefix(r.URL.Path, "/"))
		var data []byte
		ok := false
		if release := f.releases[repo+"@"+version]; release != nil {
			data, ok = release.assets[name]
		}
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if _, err := w.Write(data); err != nil {
			t.Error(err)
		}
	}))
	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		f.apiAuth = append(f.apiAuth, r.Header.Get("Authorization"))
		var repo, version string
		if n, _ := fmt.Sscanf(strings.ReplaceAll(strings.TrimPrefix(r.URL.Path, "/"), "/", " "), "repos acme %s releases tags %s", &repo, &version); n == 2 {
			release := f.releases[repo+"@"+version]
			if release == nil {
				http.NotFound(w, r)
				return
			}
			var out githubRelease
			for name := range release.assets {
				out.Assets = append(out.Assets, githubAsset{Name: name, URL: f.api.URL + "/assets/" + repo + "/" + version + "/" + name})
			}
			if !release.omitChecksumsFile {
				out.Assets = append(out.Assets, githubAsset{Name: "checksums.txt", URL: f.api.URL + "/assets/" + repo + "/" + version + "/checksums.txt"})
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Error(err)
			}
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/assets/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		repo, version, name := splitFakeAssetPath(rest)
		release := f.releases[repo+"@"+version]
		if release == nil {
			http.NotFound(w, r)
			return
		}
		if name != "checksums.txt" {
			http.Redirect(w, r, f.download.URL+"/"+rest, http.StatusFound)
			return
		}
		if r.Header.Get("Accept") != "application/octet-stream" {
			t.Errorf("checksums Accept = %q", r.Header.Get("Accept"))
		}
		if release.checksumsText != "" {
			if _, err := io.WriteString(w, release.checksumsText); err != nil {
				t.Error(err)
			}
			return
		}
		for name, sum := range release.checksums {
			if _, err := fmt.Fprintf(w, "%s  %s\n", sum, name); err != nil {
				t.Error(err)
			}
		}
	}))
	t.Cleanup(f.api.Close)
	t.Cleanup(f.download.Close)
	return f
}

func splitFakeAssetPath(path string) (repo, version, name string) {
	parts := strings.SplitN(path, "/", 3)
	if len(parts) != 3 {
		return "", "", ""
	}
	return parts[0], parts[1], parts[2]
}

func (f *fakeGitHub) release(repo, version string) *fakeRelease {
	key := repo + "@" + version
	if f.releases[key] == nil {
		f.releases[key] = &fakeRelease{assets: map[string][]byte{}, checksums: map[string]string{}}
	}
	return f.releases[key]
}

// publish adds an asset to acme/gateway v1.2.0.
func (f *fakeGitHub) publish(name string, data []byte) {
	f.publishTo("gateway", "v1.2.0", name, data)
}

func (f *fakeGitHub) publishTo(repo, version, name string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	release := f.release(repo, version)
	release.assets[name] = data
	release.checksums[name] = sha256Hex(data)
}

func (f *fakeGitHub) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *fakeGitHub) options(platforms, updates []string) depsOptions {
	return depsOptions{
		platforms: platforms,
		updates:   updates,
		apiBase:   f.api.URL,
		client:    f.api.Client(),
		token:     func(context.Context) string { return "secret-token" },
	}
}

func writeDepsProject(t *testing.T, plugins string) string {
	t.Helper()
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "katabira.yml"), []byte("config-version: v0\nplugins:\n"+plugins), 0o644); err != nil {
		t.Fatal(err)
	}
	return project
}

const gatewayDeclaration = "  packages:\n    - {name: gateway, source: github.com/acme/gateway, version: v1.2.0}\n"

func TestResolveAndInstallPlugins(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	darwin := pluginArchive(t, tarEntry{name: "README.md", body: "docs"}, tarEntry{name: "katabira-plugin-gateway", body: "darwin-binary"})
	linux := pluginArchive(t, tarEntry{name: "./katabira-plugin-gateway", body: "linux-binary"})
	gh.publish("gateway_v1.2.0_darwin_arm64.tar.gz", darwin)
	gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", linux)
	gh.publish("gateway_v1.2.0_linux_amd64.sbom.json", []byte("{}"))
	project := writeDepsProject(t, gatewayDeclaration+"    - {name: mydev, local: dev/mydev}\n")
	var out bytes.Buffer
	if err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, nil), &out); err != nil {
		t.Fatal(err)
	}

	lock, err := readPluginLock(project)
	if err != nil {
		t.Fatal(err)
	}
	gateway, _ := lock.lookup("gateway")
	if len(gateway.Assets) != 2 || gateway.Assets["darwin/arm64"].SHA256 != sha256Hex(darwin) || gateway.Assets["linux/arm64"].SHA256 != sha256Hex(linux) {
		t.Fatalf("locked assets = %+v, want darwin/arm64 and linux/arm64 from checksums.txt", gateway.Assets)
	}
	if mydev, ok := lock.lookup("mydev"); !ok || mydev.Local != "dev/mydev" || len(mydev.Assets) != 0 {
		t.Fatalf("mydev = %+v, want only local recorded", mydev)
	}
	executable := filepath.Join(pluginExecutableDirectory(project, defaultPluginInstallPath, "gateway", "v1.2.0", "linux/arm64"), "katabira-plugin-gateway")
	data, err := os.ReadFile(executable)
	if err != nil || string(data) != "linux-binary" {
		t.Fatalf("installed executable = %q, %v", data, err)
	}
	if info, err := os.Stat(executable); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("executable mode = %v, %v; want 0755", info.Mode(), err)
	}
	if _, err := os.Stat(pluginExecutableDirectory(project, defaultPluginInstallPath, "gateway", "v1.2.0", "darwin/arm64")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("darwin/arm64 was installed without --platform: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(project, defaultPluginInstallPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".staging-") {
			t.Fatalf("staging directory %s is left", e.Name())
		}
	}

	t.Run("トークンは API のホストにだけ送る", func(t *testing.T) {
		for _, auth := range gh.apiAuth {
			if auth != "Bearer secret-token" {
				t.Fatalf("API request Authorization = %q", auth)
			}
		}
		if len(gh.downloadAuth) == 0 {
			t.Fatal("no request reached the download host")
		}
		for _, auth := range gh.downloadAuth {
			if auth != "" {
				t.Fatalf("download host got Authorization %q", auth)
			}
		}
	})

	t.Run("ロック済みでインストール済みなら GitHub にアクセスしない", func(t *testing.T) {
		before := gh.requestCount()
		if err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, nil), io.Discard); err != nil {
			t.Fatal(err)
		}
		if got := gh.requestCount(); got != before {
			t.Fatalf("requests = %d, want %d", got, before)
		}
	})

	t.Run("上げ直されたリリースはロックと合わず失敗し、--update で受け入れる", func(t *testing.T) {
		replaced := pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "replaced-binary"})
		gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", replaced)
		if err := os.RemoveAll(pluginExecutableDirectory(project, defaultPluginInstallPath, "gateway", "v1.2.0", "linux/arm64")); err != nil {
			t.Fatal(err)
		}
		lockBefore, err := os.ReadFile(filepath.Join(project, pluginLockFileName))
		if err != nil {
			t.Fatal(err)
		}
		err = resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, nil), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "katabira deps --update") {
			t.Fatalf("error = %v, want sha256 mismatch", err)
		}
		if lockAfter, err := os.ReadFile(filepath.Join(project, pluginLockFileName)); err != nil || string(lockAfter) != string(lockBefore) {
			t.Fatalf("a failed deps changed katabira.lock: %v", err)
		}
		if err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, []string{"gateway"}), io.Discard); err != nil {
			t.Fatal(err)
		}
		lock, err := readPluginLock(project)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := lock.lookup("gateway"); got.Assets["linux/arm64"].SHA256 != sha256Hex(replaced) {
			t.Fatalf("lock was not updated: %+v", got.Assets)
		}
		data, err := os.ReadFile(executable)
		if err != nil || string(data) != "replaced-binary" {
			t.Fatalf("executable = %q, %v", data, err)
		}
	})

	t.Run("宣言にないプラグインの --update は失敗する", func(t *testing.T) {
		err := resolveAndInstallPlugins(t.Context(), project, gh.options(nil, []string{"nope"}), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "no such plugin") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestResolveAndInstallPluginsRejectsBadReleases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(t *testing.T, gh *fakeGitHub)
		wantErr string
	}{
		{
			name: "同じ OS・アーキに2つのアセットがあると失敗する",
			setup: func(t *testing.T, gh *fakeGitHub) {
				gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "a"}))
				gh.publish("gateway-debug_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "b"}))
			},
			wantErr: "both match platform linux/arm64",
		},
		{
			name: "チェックサムの一覧がないと失敗する",
			setup: func(t *testing.T, gh *fakeGitHub) {
				gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "a"}))
				gh.release("gateway", "v1.2.0").omitChecksumsFile = true
			},
			wantErr: "exactly one checksums.txt",
		},
		{
			name: "対象の OS・アーキのアセットがないと失敗する",
			setup: func(t *testing.T, gh *fakeGitHub) {
				gh.publish("gateway_v1.2.0_darwin_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "a"}))
			},
			wantErr: "no asset for linux/arm64",
		},
		{
			name: "実行ファイルがシンボリックリンクだと失敗する",
			setup: func(t *testing.T, gh *fakeGitHub) {
				gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", typeflag: tar.TypeSymlink, linkname: "/bin/sh"}))
			},
			wantErr: "not a regular file",
		},
		{
			name: "アーカイブの直下に実行ファイルがないと失敗する",
			setup: func(t *testing.T, gh *fakeGitHub) {
				gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "bin/katabira-plugin-gateway", body: "a"}))
			},
			wantErr: "no katabira-plugin-gateway at its root",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gh := newFakeGitHub(t)
			tt.setup(t, gh)
			project := writeDepsProject(t, gatewayDeclaration)
			err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, nil), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
			if _, err := os.Stat(pluginExecutableDirectory(project, defaultPluginInstallPath, "gateway", "v1.2.0", "linux/arm64")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("install directory exists after a failure: %v", err)
			}
		})
	}
}

func TestExtractPluginExecutableIgnoresEntriesOutsideTheRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "archive.tar.gz")
	data := pluginArchive(t,
		tarEntry{name: "../escape", body: "x"},
		tarEntry{name: "/abs/escape", body: "x"},
		tarEntry{name: "link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		tarEntry{name: "katabira-plugin-a", body: "ok"},
	)
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractPluginExecutable(archive, "katabira-plugin-a", out); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "katabira-plugin-a" {
		t.Fatalf("extracted entries = %v, want only the executable", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an entry escaped the output directory: %v", err)
	}
}

func TestPluginAssetPlatform(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"gateway_v1.2.0_linux_arm64.tar.gz":  "linux/arm64",
		"gateway_1.2.0_darwin_amd64.tar.gz":  "darwin/amd64",
		"lambroll_v1.6.1_linux_amd64.tar.gz": "linux/amd64",
		"gateway_v1.2.0_Linux_x86_64.tar.gz": "",
		"gateway_v1.2.0_linux_arm64.zip":     "",
		"linux_arm64.tar.gz":                 "",
		"checksums.txt":                      "",
	}
	for name, want := range tests {
		got, _ := pluginAssetPlatform(name)
		if got != want {
			t.Errorf("pluginAssetPlatform(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestGitHubTokenOrder(t *testing.T) {
	t.Parallel()
	env := map[string]string{"GH_TOKEN": "gh", "GITHUB_TOKEN": "github"}
	if got := githubToken(t.Context(), func(k string) string { return env[k] }); got != "gh" {
		t.Fatalf("token = %q, want GH_TOKEN", got)
	}
	delete(env, "GH_TOKEN")
	if got := githubToken(t.Context(), func(k string) string { return env[k] }); got != "github" {
		t.Fatalf("token = %q, want GITHUB_TOKEN", got)
	}
}

func TestResolveAndInstallPluginsFollowsTheDeclaration(t *testing.T) {
	t.Parallel()
	gh := newFakeGitHub(t)
	gh.publishTo("gateway", "v1.2.0", "gateway_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "gateway-1.2.0"}))
	gh.publishTo("gateway", "v1.3.0", "gateway_v1.3.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "gateway-1.3.0"}))
	gh.publishTo("fork", "v1.2.0", "gateway_v1.2.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "fork-1.2.0"}))
	gh.publishTo("other", "v1.0.0", "other_v1.0.0_linux_arm64.tar.gz", pluginArchive(t, tarEntry{name: "katabira-plugin-other", body: "other"}))
	project := t.TempDir()
	declare := func(t *testing.T, packages string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(project, "katabira.yml"), []byte("config-version: v0\nplugins:\n  packages:\n"+packages), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, nil), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	installed := func(t *testing.T, version string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(pluginExecutableDirectory(project, defaultPluginInstallPath, "gateway", version, "linux/arm64"), "katabira-plugin-gateway"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	locked := func(t *testing.T, name string) (lockedPlugin, bool) {
		t.Helper()
		lock, err := readPluginLock(project)
		if err != nil {
			t.Fatal(err)
		}
		return lock.lookup(name)
	}

	declare(t, "    - {name: gateway, source: github.com/acme/gateway, version: v1.2.0}\n    - {name: other, source: github.com/acme/other, version: v1.0.0}\n")
	if got := installed(t, "v1.2.0"); got != "gateway-1.2.0" {
		t.Fatalf("installed = %q", got)
	}
	t.Run("バージョンを変えると解決し直して入れる", func(t *testing.T) {
		declare(t, "    - {name: gateway, source: github.com/acme/gateway, version: v1.3.0}\n    - {name: other, source: github.com/acme/other, version: v1.0.0}\n")
		if got, _ := locked(t, "gateway"); got.Version != "v1.3.0" {
			t.Fatalf("locked = %+v", got)
		}
		if got := installed(t, "v1.3.0"); got != "gateway-1.3.0" {
			t.Fatalf("installed = %q", got)
		}
	})
	t.Run("同じバージョンのまま取得元を変えると入れ直す", func(t *testing.T) {
		declare(t, "    - {name: gateway, source: github.com/acme/fork, version: v1.2.0}\n    - {name: other, source: github.com/acme/other, version: v1.0.0}\n")
		if got, _ := locked(t, "gateway"); got.Source != "github.com/acme/fork" {
			t.Fatalf("locked = %+v", got)
		}
		if got := installed(t, "v1.2.0"); got != "fork-1.2.0" {
			t.Fatalf("installed = %q, want the fork's executable", got)
		}
	})
	t.Run("宣言から消したプラグインはロックから消える", func(t *testing.T) {
		declare(t, "    - {name: gateway, source: github.com/acme/fork, version: v1.2.0}\n")
		if _, ok := locked(t, "other"); ok {
			t.Fatal("other is still in katabira.lock")
		}
	})
}

func TestResolveAndInstallPluginsRejectsBadInput(t *testing.T) {
	t.Parallel()
	t.Run("チェックサムの一覧に同じファイルが2回あると失敗する", func(t *testing.T) {
		t.Parallel()
		gh := newFakeGitHub(t)
		archive := pluginArchive(t, tarEntry{name: "katabira-plugin-gateway", body: "a"})
		gh.publish("gateway_v1.2.0_linux_arm64.tar.gz", archive)
		sum := sha256Hex(archive)
		gh.release("gateway", "v1.2.0").checksumsText = sum + "  gateway_v1.2.0_linux_arm64.tar.gz\n" + strings.Repeat("0", 64) + "  gateway_v1.2.0_linux_arm64.tar.gz\n"
		project := writeDepsProject(t, gatewayDeclaration)
		err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{"linux/arm64"}, nil), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "listed twice") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("--platform は os/arch の形でなければ失敗する", func(t *testing.T) {
		t.Parallel()
		gh := newFakeGitHub(t)
		project := writeDepsProject(t, gatewayDeclaration)
		for _, platform := range []string{"linux", "linux/x86_64", "windows/amd64"} {
			err := resolveAndInstallPlugins(t.Context(), project, gh.options([]string{platform}, nil), io.Discard)
			if err == nil || !strings.Contains(err.Error(), "must be <os>/<arch>") {
				t.Errorf("--platform %s: error = %v", platform, err)
			}
		}
	})
}
