package katabira

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseProjectConfigPlugins(t *testing.T) {
	t.Parallel()
	base := "config-version: v0\nplugins:\n"
	tests := []struct {
		name    string
		plugins string
		wantErr string
	}{
		{name: "GitHub のプラグインとローカルのプラグインを受け付ける", plugins: "  packages:\n    - {name: gateway, source: github.com/acme/katabira-plugin-gateway, version: v1.2.0}\n    - {name: mydev, local: plugins-dev/mydev}\n"},
		{name: "名前に大文字は使えない", plugins: "  packages:\n    - {name: Gateway, source: github.com/acme/x, version: v1}\n", wantErr: "must start with a lowercase letter"},
		{name: "組み込みのプロバイダー名は使えない", plugins: "  packages:\n    - {name: openai, source: github.com/acme/x, version: v1}\n", wantErr: "built-in provider"},
		{name: "組み込みのプロバイダーの別名も使えない", plugins: "  packages:\n    - {name: claude, source: github.com/acme/x, version: v1}\n", wantErr: "built-in provider"},
		{name: "同じ名前は2回宣言できない", plugins: "  packages:\n    - {name: a, source: github.com/acme/x, version: v1}\n    - {name: a, local: dev}\n", wantErr: "duplicate plugin name"},
		{name: "GitHub 以外の取得元は使えない", plugins: "  packages:\n    - {name: a, source: gitlab.com/acme/x, version: v1}\n", wantErr: "github.com/<owner>/<repository>"},
		{name: "バージョンにスラッシュは使えない", plugins: "  packages:\n    - {name: a, source: github.com/acme/x, version: v1/../x}\n", wantErr: "release tag"},
		{name: "local と source は同時に書けない", plugins: "  packages:\n    - {name: a, local: dev, source: github.com/acme/x}\n", wantErr: "local together with source"},
		{name: "local はプロジェクト全体を指せない", plugins: "  packages:\n    - {name: a, local: .}\n", wantErr: "inside the project"},
		{name: "local はプロジェクトの外を指せない", plugins: "  packages:\n    - {name: a, local: ../outside}\n", wantErr: "inside the project"},
		{name: "local に絶対パスは使えない", plugins: "  packages:\n    - {name: a, local: /opt/plugin}\n", wantErr: "relative to the project"},
		{name: "install-path はプロジェクト全体を指せない", plugins: "  install-path: ./\n", wantErr: "plugins.install-path"},
		{name: "install-path はプロジェクトの外を指せない", plugins: "  install-path: a/../../b\n", wantErr: "plugins.install-path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := parseProjectConfig([]byte(base + tt.plugins))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("parseProjectConfig() error = %v", err)
				}
				if got := cfg.Plugins.installPath(); got != defaultPluginInstallPath {
					t.Fatalf("installPath() = %q, want default %q", got, defaultPluginInstallPath)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("parseProjectConfig() error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestPluginsDeclarationHash(t *testing.T) {
	t.Parallel()
	a := pluginDeclaration{Name: "a", Source: "github.com/acme/a", Version: "v1"}
	b := pluginDeclaration{Name: "b", Local: "dev/b/"}
	hash := func(t *testing.T, c pluginsConfig) string {
		t.Helper()
		h, err := c.declarationHash()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	original := hash(t, pluginsConfig{InstallPath: ".katabira/plugins", Packages: []pluginDeclaration{a, b}})
	t.Run("宣言の順番と install-path は影響しない", func(t *testing.T) {
		t.Parallel()
		reordered := pluginsConfig{InstallPath: "vendor/plugins", Packages: []pluginDeclaration{{Name: "b", Local: "dev/b"}, a}}
		if got := hash(t, reordered); got != original {
			t.Fatalf("hash = %s, want %s", got, original)
		}
	})
	t.Run("バージョンが変わると変わる", func(t *testing.T) {
		t.Parallel()
		changed := a
		changed.Version = "v2"
		if got := hash(t, pluginsConfig{Packages: []pluginDeclaration{changed, b}}); got == original {
			t.Fatal("hash did not change with the version")
		}
	})
	t.Run("local のディレクトリが変わると変わる", func(t *testing.T) {
		t.Parallel()
		if got := hash(t, pluginsConfig{Packages: []pluginDeclaration{a, {Name: "b", Local: "dev/c"}}}); got == original {
			t.Fatal("hash did not change with the local directory")
		}
	})
}

func TestPluginLockRoundTrip(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, err := readPluginLock(project); !errors.Is(err, errPluginLockMissing) {
		t.Fatalf("readPluginLock() error = %v, want errPluginLockMissing", err)
	}
	want := pluginLock{
		LockVersion:     pluginLockVersion,
		DeclarationHash: "sha256:abc",
		Plugins: []lockedPlugin{
			{Name: "mydev", Local: "dev/mydev"},
			{Name: "gateway", Source: "github.com/acme/gateway", Version: "v1.2.0", ChecksumsFile: "checksums.txt", Assets: map[string]lockedAsset{
				"linux/arm64":  {File: "gateway_v1.2.0_linux_arm64.tar.gz", SHA256: "c09d"},
				"darwin/arm64": {File: "gateway_v1.2.0_darwin_arm64.tar.gz", SHA256: "3b1e"},
			}},
		},
	}
	if err := writePluginLock(project, want); err != nil {
		t.Fatal(err)
	}
	got, err := readPluginLock(project)
	if err != nil {
		t.Fatal(err)
	}
	if got.Plugins[0].Name != "gateway" || got.Plugins[1].Name != "mydev" {
		t.Fatalf("plugins are not sorted by name: %+v", got.Plugins)
	}
	gateway, ok := got.lookup("gateway")
	if !ok || gateway.Assets["linux/arm64"].SHA256 != "c09d" || gateway.ChecksumsFile != "checksums.txt" {
		t.Fatalf("gateway = %+v", gateway)
	}
	if _, err := os.Stat(filepath.Join(project, pluginLockFileName+".tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary lock file is left: %v", err)
	}
	if err := os.WriteFile(filepath.Join(project, pluginLockFileName), []byte("lock-version: v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPluginLock(project); err == nil || !strings.Contains(err.Error(), "lock-version") {
		t.Fatalf("readPluginLock() error = %v, want lock-version error", err)
	}
}
