package katabira

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
	"gopkg.in/yaml.v3"
)

var (
	testPluginsMu  sync.Mutex
	testPluginsDir string
	testPlugins    = map[string]string{}
)

func TestMain(m *testing.M) {
	code := m.Run()
	if testPluginsDir != "" {
		if err := os.RemoveAll(testPluginsDir); err != nil {
			fmt.Fprintln(os.Stderr, "remove test plugins:", err)
		}
	}
	os.Exit(code)
}

// buildTestPlugin builds the Go package pkg once per test binary and returns
// the executable's path.
func buildTestPlugin(t *testing.T, pkg string) string {
	t.Helper()
	testPluginsMu.Lock()
	defer testPluginsMu.Unlock()
	if path, ok := testPlugins[pkg]; ok {
		return path
	}
	if testPluginsDir == "" {
		dir, err := os.MkdirTemp("", "katabira-test-plugins-")
		if err != nil {
			t.Fatal(err)
		}
		testPluginsDir = dir
	}
	path := filepath.Join(testPluginsDir, strings.ReplaceAll(strings.Trim(pkg, "./"), "/", "-"))
	out, err := exec.Command("go", "build", "-o", path, pkg).CombinedOutput()
	if err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	testPlugins[pkg] = path
	return path
}

// installLocalTestPlugin copies the built plugin into a local plugin
// directory of project and returns its declaration.
func installLocalTestPlugin(t *testing.T, project, name, pkg string) pluginDeclaration {
	t.Helper()
	p := pluginDeclaration{Name: name, Local: "dev/" + name}
	copyExecutable(t, buildTestPlugin(t, pkg), filepath.Join(project, "dev", name, p.executableName()))
	return p
}

func copyExecutable(t *testing.T, src, dest string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func settingsOf(t *testing.T, text string) renderedSettings {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	settings, err := newRenderedSettings(doc.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func startTestPlugin(t *testing.T, launch pluginLaunch, p pluginDeclaration, settings string) provider {
	t.Helper()
	built, err := launch.start(t.Context(), p, settingsOf(t, settings))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closePluginProvider(t, built); err != nil {
			t.Error(err)
		}
	})
	return built
}

func askPlugin(ctx context.Context, p provider, text string) (string, error) {
	llm, err := p.Model(ctx, "m1")
	if err != nil {
		return "", err
	}
	req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText(text, genai.RoleUser)}}
	var answer string
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return "", err
		}
		answer += resp.Content.Parts[0].Text
	}
	return answer, nil
}

func askOutput(t *testing.T, p provider, text string) string {
	t.Helper()
	answer, err := askPlugin(t.Context(), p, text)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(answer), &result); err != nil {
		t.Fatalf("answer %q: %v", answer, err)
	}
	return result.Output
}

func TestPluginProviderLocal(t *testing.T) {
	project := t.TempDir()
	p := installLocalTestPlugin(t, project, "probe", "./testdata/plugins/probe")
	launch := pluginLaunch{project: project, plugins: pluginsConfig{InstallPath: defaultPluginInstallPath, Packages: []pluginDeclaration{p}}}
	t.Setenv("KATABIRA_TEST_SECRET", "s3cret")
	built := startTestPlugin(t, launch, p, "{}")

	t.Run("モデル名と入力がプラグインに届く", func(t *testing.T) {
		got, err := askPlugin(t.Context(), built, "hello")
		if err != nil || got != `{"output":"m1:hello","status":"success"}` {
			t.Fatalf("answer = %q, %v", got, err)
		}
	})
	t.Run("katabira の環境変数はプラグインに渡らない", func(t *testing.T) {
		if got := askOutput(t, built, "env:KATABIRA_TEST_SECRET"); got != "<unset>" {
			t.Fatalf("output = %q; the plugin saw KATABIRA_TEST_SECRET", got)
		}
		if got := askOutput(t, built, "env:PATH"); got == "<unset>" || got == "" {
			t.Fatalf("output = %q; want PATH passed", got)
		}
	})
	t.Run("gRPC の既定の上限 4 MiB を超える入力を渡せる", func(t *testing.T) {
		text := "size" + strings.Repeat("x", 6<<20)
		got, err := askPlugin(t.Context(), built, text)
		if err != nil || !strings.Contains(got, fmt.Sprint(len(text))) {
			t.Fatalf("answer = %.100q, %v", got, err)
		}
	})
	t.Run("gRPC の既定の上限 4 MiB を超える応答を受け取れる", func(t *testing.T) {
		if got := askOutput(t, built, fmt.Sprintf("big:%d", 6<<20)); len(got) != 6<<20 {
			t.Fatalf("output length = %d, want %d", len(got), 6<<20)
		}
	})
	t.Run("同じプラグインを同時に呼べる", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := range 8 {
			wg.Go(func() {
				want := fmt.Sprintf("m1:call-%d", i)
				got, err := askPlugin(t.Context(), built, fmt.Sprintf("call-%d", i))
				if err != nil || !strings.Contains(got, want) {
					errs <- fmt.Errorf("call %d: answer = %q, %v", i, got, err)
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
	})
	t.Run("キャンセルで実行中の呼び出しが終わる", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(200*time.Millisecond, cancel)
		done := make(chan error, 1)
		go func() {
			_, err := askPlugin(ctx, built, "wait")
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the plugin call did not end after cancel")
		}
	})
	t.Run("WebSearch と WebFetch を提供するプラグインは両方を使える", func(t *testing.T) {
		searcher, ok := built.(webSearcher)
		if !ok {
			t.Fatal("provider does not implement webSearcher")
		}
		result, err := searcher.WebSearch(t.Context(), "m1", "katabira")
		if err != nil || result.Content != "m1 searched katabira" || len(result.Sources) != 1 {
			t.Fatalf("search result = %+v, %v", result, err)
		}
		fetcher, ok := built.(webFetcher)
		if !ok {
			t.Fatal("provider does not implement webFetcher")
		}
		result, err = fetcher.WebFetch(t.Context(), "m1", "https://example.com/a")
		if err != nil || result.Content != "m1 fetched https://example.com/a" || len(result.Sources) != 1 || result.Sources[0].URL != "https://example.com/a" {
			t.Fatalf("fetch result = %+v, %v", result, err)
		}
	})
	t.Run("ツール定義とシステム指示がプラグインに届く", func(t *testing.T) {
		llm, err := built.Model(t.Context(), "m1")
		if err != nil {
			t.Fatal(err)
		}
		req := &model.LLMRequest{
			Contents: []*genai.Content{genai.NewContentFromText("describe", genai.RoleUser)},
			Config: &genai.GenerateContentConfig{
				SystemInstruction: genai.NewContentFromText("be brief", genai.RoleUser),
				Tools:             []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{Name: "Read"}, {Name: "Write"}}}},
			},
		}
		for resp, err := range llm.GenerateContent(t.Context(), req, false) {
			if err != nil || !strings.Contains(resp.Content.Parts[0].Text, "2:be brief") {
				t.Fatalf("response = %+v, %v", resp, err)
			}
		}
	})
	t.Run("ツール呼び出しと利用量がプラグインから届く", func(t *testing.T) {
		llm, err := built.Model(t.Context(), "m1")
		if err != nil {
			t.Fatal(err)
		}
		req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("tool", genai.RoleUser)}}
		for resp, err := range llm.GenerateContent(t.Context(), req, false) {
			if err != nil {
				t.Fatal(err)
			}
			call := resp.Content.Parts[0].FunctionCall
			if call == nil || call.ID != "call-1" || call.Name != "Read" || call.Args["path"] != "a.txt" {
				t.Fatalf("function call = %+v", call)
			}
			if resp.UsageMetadata == nil || resp.UsageMetadata.PromptTokenCount != 7 || resp.FinishReason != genai.FinishReasonStop {
				t.Fatalf("response = %+v", resp)
			}
		}
	})
	t.Run("プラグイン内の panic はその呼び出しのエラーになり、プラグインは動き続ける", func(t *testing.T) {
		_, err := askPlugin(t.Context(), built, "panic")
		if err == nil || !strings.Contains(err.Error(), "plugin panicked") {
			t.Fatalf("error = %v, want plugin panicked", err)
		}
		if got := askOutput(t, built, "still alive"); got != "m1:still alive" {
			t.Fatalf("output after panic = %q", got)
		}
	})
}

// pluginProcessRunning reports whether a process runs the executable at path.
func pluginProcessRunning(t *testing.T, path string) bool {
	t.Helper()
	err := exec.Command("pgrep", "-f", path).Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

// closePluginProvider closes a provider started from a plugin, failing the
// test when the provider does not hold a process to close.
func closePluginProvider(t *testing.T, built provider) error {
	t.Helper()
	closer, ok := built.(io.Closer)
	if !ok {
		t.Fatalf("plugin provider %T does not implement io.Closer", built)
	}
	return closer.Close()
}

func TestPluginProviderStopsTheProcess(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	p := installLocalTestPlugin(t, project, "probe", "./testdata/plugins/probe")
	launch := pluginLaunch{project: project, plugins: pluginsConfig{Packages: []pluginDeclaration{p}}}
	executable := filepath.Join(project, filepath.FromSlash(p.Local), p.executableName())
	running := func() bool { return pluginProcessRunning(t, executable) }
	built, err := launch.start(t.Context(), p, settingsOf(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	if !running() {
		t.Fatal("plugin process is not running after start")
	}
	if err := closePluginProvider(t, built); err != nil {
		t.Fatal(err)
	}
	if running() {
		t.Fatal("plugin process is still running after Close")
	}
}

func TestPluginProviderStartFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		pkg      string
		serving  bool
		settings string
		wantErr  string
	}{
		{name: "serve はローカルのプラグインを起動しない", pkg: "./testdata/plugins/probe", serving: true, settings: "{}", wantErr: "serve runs only plugins installed by katabira deps"},
		{name: "Configure のエラーで起動を止める", pkg: "./testdata/plugins/probe", settings: "fail: bad credential", wantErr: "bad credential"},
		{name: "知らない設定キーで起動を止める", pkg: "./testdata/plugins/probe", settings: "unknown: 1", wantErr: "decode plugin settings:"},
		{name: "プロバイダーを提供しないプラグインを拒む", pkg: "./testdata/plugins/notprovider", settings: "{}", wantErr: "does not serve a katabira provider"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			p := installLocalTestPlugin(t, project, "x", tt.pkg)
			launch := pluginLaunch{project: project, plugins: pluginsConfig{Packages: []pluginDeclaration{p}}, serving: tt.serving}
			_, err := launch.start(t.Context(), p, settingsOf(t, tt.settings))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestPluginLaunchRefusesSymlinkedDirectories(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	real := filepath.Join(project, "real")
	copyExecutable(t, buildTestPlugin(t, "./testdata/plugins/probe"), filepath.Join(real, "katabira-plugin-x"))
	if err := os.MkdirAll(filepath.Join(project, "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(project, "dev", "x")); err != nil {
		t.Fatal(err)
	}
	p := pluginDeclaration{Name: "x", Local: "dev/x"}
	launch := pluginLaunch{project: project, plugins: pluginsConfig{Packages: []pluginDeclaration{p}}}
	_, err := launch.start(t.Context(), p, settingsOf(t, "{}"))
	if err == nil || !strings.Contains(err.Error(), "goes through a symbolic link") {
		t.Fatalf("error = %v, want the symbolic link refused", err)
	}
}

func TestPluginLaunchExecutableFromLock(t *testing.T) {
	t.Parallel()
	gateway := pluginDeclaration{Name: "gateway", Source: "github.com/acme/gateway", Version: "v1.2.0"}
	plugins := pluginsConfig{InstallPath: defaultPluginInstallPath, Packages: []pluginDeclaration{gateway}}
	hash, err := plugins.declarationHash()
	if err != nil {
		t.Fatal(err)
	}
	locked := lockedPlugin{Name: "gateway", Source: gateway.Source, Version: gateway.Version, Assets: map[string]lockedAsset{currentPlatform(): {File: "a.tar.gz", SHA256: "00"}}}
	installedWithMarker := func(t *testing.T, project string, marker pluginVerification) string {
		t.Helper()
		dir := pluginExecutableDirectory(project, defaultPluginInstallPath, "gateway", "v1.2.0", currentPlatform())
		path := filepath.Join(dir, gateway.executableName())
		copyExecutable(t, buildTestPlugin(t, "./testdata/plugins/probe"), path)
		if err := writeVerifiedMarker(dir, marker); err != nil {
			t.Fatal(err)
		}
		return path
	}
	installed := func(t *testing.T, project string) string {
		t.Helper()
		return installedWithMarker(t, project, pluginVerification{source: gateway.Source, sha256: "00"})
	}
	tests := []struct {
		name    string
		setup   func(t *testing.T, project string)
		wantErr string
	}{
		{name: "ロックがなければ deps を促す", setup: func(t *testing.T, project string) { installed(t, project) }, wantErr: "is not installed; run katabira deps"},
		{name: "宣言とロックが合わなければ deps を促す", setup: func(t *testing.T, project string) {
			installed(t, project)
			if err := writePluginLock(project, pluginLock{LockVersion: pluginLockVersion, DeclarationHash: "sha256:old", Plugins: []lockedPlugin{locked}}); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "does not match the plugins in katabira.yml"},
		{name: "この OS・アーキがインストールされていなければ --platform を促す", setup: func(t *testing.T, project string) {
			if err := writePluginLock(project, pluginLock{LockVersion: pluginLockVersion, DeclarationHash: hash, Plugins: []lockedPlugin{locked}}); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "katabira deps --platform " + currentPlatform()},
		{name: "インストール済みのものがロックと違う取得元なら拒む", setup: func(t *testing.T, project string) {
			installedWithMarker(t, project, pluginVerification{source: "github.com/other/gateway", sha256: "00"})
			if err := writePluginLock(project, pluginLock{LockVersion: pluginLockVersion, DeclarationHash: hash, Plugins: []lockedPlugin{locked}}); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "is not installed as katabira.lock records"},
		{name: "インストール済みのものがロックと違うハッシュなら拒む", setup: func(t *testing.T, project string) {
			installedWithMarker(t, project, pluginVerification{source: gateway.Source, sha256: "ff"})
			if err := writePluginLock(project, pluginLock{LockVersion: pluginLockVersion, DeclarationHash: hash, Plugins: []lockedPlugin{locked}}); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "is not installed as katabira.lock records"},
		{name: "実行ファイルがシンボリックリンクなら拒む", setup: func(t *testing.T, project string) {
			path := installed(t, project)
			if err := os.Rename(path, path+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+".real", path); err != nil {
				t.Fatal(err)
			}
			if err := writePluginLock(project, pluginLock{LockVersion: pluginLockVersion, DeclarationHash: hash, Plugins: []lockedPlugin{locked}}); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "not an executable regular file"},
		{name: "ロックどおりにインストールされていれば起動できる", setup: func(t *testing.T, project string) {
			installed(t, project)
			if err := writePluginLock(project, pluginLock{LockVersion: pluginLockVersion, DeclarationHash: hash, Plugins: []lockedPlugin{locked}}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			tt.setup(t, project)
			launch := pluginLaunch{project: project, plugins: plugins, serving: true}
			built, err := launch.start(t.Context(), gateway, settingsOf(t, "{}"))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if err := closePluginProvider(t, built); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestRunProjectWithEchoPlugin(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	copyExecutable(t, buildTestPlugin(t, "./cmd/katabira-plugin-echo"), filepath.Join(project, "dev", "echo", "katabira-plugin-echo"))
	files := map[string]string{
		"katabira.yml":         "config-version: v0\nplugins:\n  packages:\n    - {name: echo, local: dev/echo}\n",
		"profiles.yml":         "profiles:\n  main:\n    default: {provider: echo, model: any}\n    providers:\n      echo:\n        prefix: \"echo: \"\n",
		"nodes/greet/SKILL.md": "---\nname: greet\ndescription: greet\n---\nGreet.\n",
	}
	for name, content := range files {
		path := filepath.Join(project, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := runProjectWithTag(t.Context(), project, strings.NewReader("hello plugin"), io.Discard, "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	data, err := os.ReadFile(filepath.Join(project, ".katabira", "runs", runs[0].Name(), "nodes", "greet", "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"status": "success"`) || !strings.Contains(string(data), "echo: hello plugin") {
		t.Fatalf("greet result = %s", data)
	}
	if pluginProcessRunning(t, filepath.Join(project, "dev", "echo", "katabira-plugin-echo")) {
		t.Fatal("the plugin process is still running after the run ended")
	}
}

func TestPrepareServerRefusesLocalPlugins(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	copyExecutable(t, buildTestPlugin(t, "./cmd/katabira-plugin-echo"), filepath.Join(project, "dev", "echo", "katabira-plugin-echo"))
	files := map[string]string{
		"katabira.yml":         "config-version: v0\nplugins:\n  packages:\n    - {name: echo, local: dev/echo}\nendpoints:\n  - path: /hook\n    auth: {type: none}\n",
		"profiles.yml":         "profiles:\n  main:\n    default: {provider: echo, model: any}\n    providers:\n      echo: {}\n",
		"nodes/greet/SKILL.md": "---\nname: greet\ndescription: greet\n---\nGreet.\n",
	}
	for name, content := range files {
		path := filepath.Join(project, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := prepareServer(t.Context(), project, "", "")
	if err == nil || !strings.Contains(err.Error(), "serve runs only plugins installed by katabira deps") {
		t.Fatalf("error = %v, want the local plugin refused", err)
	}
}

func TestRenderedSettingsEncodeJSONKeepsScalarText(t *testing.T) {
	t.Parallel()
	settings := settingsOf(t, "account: 012345\nratio: 1.10\ncount: 3\nenabled: true\nnothing: null\ndate: 2001-12-14\nquoted: \"42\"\nlist: [a, 07]\nnested: {key: 0x1F}\n")
	data, err := settings.encodeJSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"account":"012345","count":3,"date":"2001-12-14","enabled":true,"list":["a","07"],"nested":{"key":"0x1F"},"nothing":null,"quoted":"42","ratio":1.10}`
	if string(data) != want {
		t.Fatalf("JSON = %s\nwant   %s", data, want)
	}
}

func TestPluginFromGitHubReleaseThroughRunAndServe(t *testing.T) {
	t.Parallel()
	echo, err := os.ReadFile(buildTestPlugin(t, "./cmd/katabira-plugin-echo"))
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "katabira-plugin-echo", Mode: 0o755, Size: int64(len(echo)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(echo); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	gh := newFakeGitHub(t)
	gh.publishTo("echo", "v0.1.0", "echo_v0.1.0_"+strings.ReplaceAll(currentPlatform(), "/", "_")+".tar.gz", archive.Bytes())
	project := t.TempDir()
	files := map[string]string{
		"katabira.yml":         "config-version: v0\nplugins:\n  packages:\n    - {name: echo, source: github.com/acme/echo, version: v0.1.0}\nendpoints:\n  - path: /hook\n    auth: {type: none}\n",
		"profiles.yml":         "profiles:\n  main:\n    default: {provider: echo, model: any}\n    providers:\n      echo:\n        prefix: \"released: \"\n",
		"nodes/greet/SKILL.md": "---\nname: greet\ndescription: greet\n---\nGreet.\n",
	}
	for name, content := range files {
		path := filepath.Join(project, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := resolveAndInstallPlugins(t.Context(), project, gh.options(nil, nil), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runProjectWithTag(t.Context(), project, strings.NewReader("from a release"), io.Discard, "", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadDir(filepath.Join(project, ".katabira", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	data, err := os.ReadFile(filepath.Join(project, ".katabira", "runs", runs[0].Name(), "nodes", "greet", "result.json"))
	if err != nil || !strings.Contains(string(data), "released: from a release") {
		t.Fatalf("greet result = %s, %v", data, err)
	}
	executable := filepath.Join(pluginExecutableDirectory(project, defaultPluginInstallPath, "echo", "v0.1.0", currentPlatform()), "katabira-plugin-echo")
	if pluginProcessRunning(t, executable) {
		t.Fatal("the plugin is still running after the run ended")
	}
	server, err := prepareServer(t.Context(), project, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !pluginProcessRunning(t, executable) {
		t.Fatal("serve did not start the installed plugin")
	}
	server.close()
	if pluginProcessRunning(t, executable) {
		t.Fatal("the plugin is still running after serve stopped")
	}
}
