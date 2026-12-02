package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type policyFixture struct {
	project string
	temp    string
	outside string
	home    string
	policy  *toolPolicy
}

func newPolicyFixture(t *testing.T, allowedTools string, deny []string) policyFixture {
	t.Helper()
	f := policyFixture{project: t.TempDir(), temp: t.TempDir(), outside: t.TempDir(), home: t.TempDir()}
	f.policy = f.newPolicy(t, allowedTools, deny)
	return f
}

func (f policyFixture) newPolicy(t *testing.T, allowedTools string, deny []string) *toolPolicy {
	t.Helper()
	tokens, err := splitRuleList(allowedTools)
	if err != nil {
		t.Fatal(err)
	}
	allow, err := parseRules(tokens, false)
	if err != nil {
		t.Fatal(err)
	}
	denyRules, err := parseRules(deny, true)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := newToolPolicy(f.project, f.home, []string{f.temp}, allow, denyRules)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestSplitRuleList(t *testing.T) {
	t.Parallel()
	got, err := splitRuleList("Bash(npm run test:*)  Read\tEdit(reports/**)")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Bash(npm run test:*)", "Read", "Edit(reports/**)"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, bad := range []string{"Bash(git", "Bash)git("} {
		if _, err := splitRuleList(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestParseRulesRejectsUnknownAndMisplacedRules(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		token   string
		forDeny bool
		wantErr string
	}{
		{"綴り違いのツール名", "Reed", false, "unknown tool"},
		{"Write にパターン", "Write(reports/**)", false, "use Edit(reports/**)"},
		{"Grep にパターン", "Grep(docs/**)", false, "use Read(docs/**)"},
		{"否定パターン", "Read(!x)", false, "negated"},
		{"deny に Glob", "Glob", true, "deny supports"},
		{"空のパターン", "Read()", false, "empty pattern"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseRules([]string{tt.token}, tt.forDeny)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
	if _, err := parseRules([]string{"Read", "Glob", "Grep", "Write", "Edit", "Edit(a/**)", "Bash", "Bash(git:*)", "ReadNodeResult"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestPathPatternMatching(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		pattern string
		forDeny bool
		path    string
		want    bool
	}{
		{".env*", true, ".env", true},
		{".env*", true, "a/b/.env.local", true},
		{"secrets", true, "x/secrets/key.pem", true},
		{"secrets/**", true, "x/secrets/key.pem", true},
		{"secrets/**", false, "x/secrets/key.pem", false},
		{"secrets/**", false, "secrets/key.pem", true},
		{"/nodes/**", true, "nodes/a/SKILL.md", true},
		{"/nodes/**", true, "x/nodes/a.sh", false},
		{"reports/**", false, "reports/2026/r.md", true},
		{"reports/**", false, "other/r.md", false},
		{"docs/*.md", false, "docs/a.md", true},
		{"docs/*.md", false, "docs/sub/a.md", false},
		{"docs/**/*.md", false, "docs/sub/a.md", true},
	} {
		p, err := parsePathPattern(tt.pattern, tt.forDeny)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.matches(strings.Split(tt.path, "/"), false); got != tt.want {
			t.Errorf("%q(deny=%v) on %q = %v, want %v", tt.pattern, tt.forDeny, tt.path, got, tt.want)
		}
	}
}

func TestToolPolicyFileAccess(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Edit", []string{"Read(.env*)", "Edit(.git/**)"})
	mustWrite(t, filepath.Join(f.project, ".env"), "SECRET=1")
	mustWrite(t, filepath.Join(f.outside, "secret.txt"), "x")
	for _, tt := range []struct {
		name  string
		write bool
		path  string
		ok    bool
	}{
		{"プロジェクト内は読める", false, "README.md", true},
		{"プロジェクト内は書ける", true, "reports/r.md", true},
		{"nodes 配下は書けない", true, "nodes/a/SKILL.md", false},
		{"大文字の Nodes も書けない", true, "Nodes/a.sh", false},
		{"katabira.yml は書けない", true, "katabira.yml", false},
		{"katabira.yaml は書けない", true, "katabira.yaml", false},
		{".mcp.json は書けない", true, ".mcp.json", false},
		{"profiles.yml は読めない", false, "profiles.yml", false},
		{"profiles.yml は書けない", true, "profiles.yml", false},
		{"nodes 配下は読める", false, "nodes/a/SKILL.md", true},
		{".katabira は読めない", false, ".katabira/runs/x/result.json", false},
		{".katabira は書けない", true, ".katabira/runs/x/result.json", false},
		{"Read の deny は読めない", false, ".env", false},
		{"Read の deny は書けもしない", true, ".env", false},
		{"Edit の deny は書けない", true, ".git/config", false},
		{"Edit の deny でも読める", false, ".git/config", true},
		{"親ディレクトリ経由の外は読めない", false, "../" + filepath.Base(f.outside) + "/secret.txt", false},
		{"外の絶対パスは読めない", false, filepath.Join(f.outside, "secret.txt"), false},
		{"ホーム配下は読めない", false, "~/x", false},
		{"一時ディレクトリは書ける", true, filepath.Join(f.temp, "work.txt"), true},
		{"一時ディレクトリは読める", false, filepath.Join(f.temp, "work.txt"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.write {
				_, err = f.policy.checkWrite(tt.path)
			} else {
				_, err = f.policy.checkRead(tt.path)
			}
			if (err == nil) != tt.ok {
				t.Fatalf("%s write=%v: err = %v, want ok=%v", tt.path, tt.write, err, tt.ok)
			}
		})
	}
}

func TestToolPolicyProtectsSelectedExternalProfile(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Edit", nil)
	f.policy = f.newPolicy(t, "Read Edit Read(//"+strings.TrimPrefix(f.outside, "/")+"/**) Edit(//"+strings.TrimPrefix(f.outside, "/")+"/**)", nil)
	profile := filepath.Join(f.outside, "custom.yml")
	mustWrite(t, profile, "profiles: {}\n")
	if err := f.policy.protectProfile(profile); err != nil {
		t.Fatal(err)
	}
	for _, check := range []func(string) (string, error){f.policy.checkRead, f.policy.checkWrite} {
		if _, err := check(profile); err == nil {
			t.Fatalf("selected profile %s was accessible", profile)
		}
	}
}

func TestToolPolicyNodeRulesNarrowProjectAndOpenOutside(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "", nil)
	policy := f.newPolicy(t, "Edit(reports/**) Read(//"+strings.TrimPrefix(f.outside, "/")+"/**)", []string{"Read(//" + strings.TrimPrefix(f.outside, "/") + "/private/**)"})
	mustWrite(t, filepath.Join(f.outside, "doc.md"), "x")
	mustWrite(t, filepath.Join(f.outside, "private", "key"), "x")
	cases := []struct {
		name  string
		write bool
		path  string
		ok    bool
	}{
		{"Edit パターンの中は書ける", true, "reports/2026/r.md", true},
		{"Edit パターンの外は書けない", true, "notes/n.md", false},
		{"Read 指定がないのでプロジェクト全体を読める", false, "notes/n.md", true},
		{"明示した外部パスは読める", false, filepath.Join(f.outside, "doc.md"), true},
		{"明示した外部パスでも書けない", true, filepath.Join(f.outside, "doc.md"), false},
		{"deny が外部の許可より優先", false, filepath.Join(f.outside, "private", "key"), false},
		{"Edit で絞っても一時ディレクトリは書ける", true, filepath.Join(f.temp, "t"), true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.write {
				_, err = policy.checkWrite(tt.path)
			} else {
				_, err = policy.checkRead(tt.path)
			}
			if (err == nil) != tt.ok {
				t.Fatalf("%s: err = %v, want ok=%v", tt.path, err, tt.ok)
			}
		})
	}
}

func TestToolPolicyHomePattern(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "", nil)
	policy := f.newPolicy(t, "Read(~/src/other/**)", nil)
	mustWrite(t, filepath.Join(f.home, "src", "other", "a.go"), "x")
	mustWrite(t, filepath.Join(f.home, ".aws", "credentials"), "x")
	if _, err := policy.checkRead("~/src/other/a.go"); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.checkRead(filepath.Join(f.home, ".aws", "credentials")); err == nil {
		t.Fatal("home outside the allowed pattern was readable")
	}
}

func TestToolPolicyProjectUnderTempStillNarrowed(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	project := filepath.Join(temp, "project")
	if err := os.MkdirAll(project, 0755); err != nil {
		t.Fatal(err)
	}
	allow, err := parseRules([]string{"Edit(reports/**)"}, false)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := newToolPolicy(project, t.TempDir(), []string{temp}, allow, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.checkWrite("notes/n.md"); err == nil {
		t.Fatal("project rules were bypassed because the project is under the temp directory")
	}
	if _, err := policy.checkWrite("nodes/a.sh"); err == nil {
		t.Fatal("builtin protection was bypassed because the project is under the temp directory")
	}
}

func TestToolPolicySymlinks(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Edit", nil)
	if err := os.MkdirAll(filepath.Join(f.project, "nodes"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.project, "reports"), 0755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, filepath.Join(f.project, "nodes"), filepath.Join(f.project, "reports", "link"))
	mustSymlink(t, filepath.Join(f.outside, "missing"), filepath.Join(f.project, "reports", "dangling"))
	mustSymlink(t, f.outside, filepath.Join(f.project, "escape"))
	altProject := t.TempDir()
	other := filepath.Join(altProject, "real-nodes")
	if err := os.MkdirAll(other, 0755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, other, filepath.Join(altProject, "nodes"))
	altPolicy, err := newToolPolicy(altProject, f.home, []string{f.temp}, f.policy.allow, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		policy *toolPolicy
		path   string
	}{
		{"リンク経由で nodes に書けない", f.policy, "reports/link/a.sh"},
		{"リンク切れのリンクに書けない", f.policy, "reports/dangling"},
		{"外を指すリンク経由で書けない", f.policy, "escape/x"},
		{"nodes 自体がリンクでも書けない", altPolicy, "nodes/a.sh"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.policy.checkWrite(tt.path); err == nil {
				t.Fatalf("%s was writable", tt.path)
			}
		})
	}
}

func TestCheckBash(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Bash(git:*) Bash(jq *) Bash(rm *)", []string{"Bash(rm *)", "Bash(git push *)"})
	for _, tt := range []struct {
		name    string
		command string
		ok      bool
	}{
		{"許可したコマンド", "git status", true},
		{"引数なし", "git", true},
		{"&& でつないだ2つ", "git status && jq .", true},
		{"パイプ", "git log | jq -r .", true},
		{"改行区切り", "git status\njq .", true},
		{"fd 複製", "git log 2>&1", true},
		{"/dev/null へのリダイレクト", "git log > /dev/null", true},
		{"プロジェクト内へのリダイレクト", "git log > reports/x", true},
		{"クォートした引数", `jq -r '.a | .b' "file name.json"`, true},
		{"許可していないコマンドが混ざる", "git status; ls", false},
		{"コマンド置換", "git log $(ls)", false},
		{"バッククォート", "git log `ls`", false},
		{"変数展開", "git log $X", false},
		{"環境変数の前置", "FOO=1 git status", false},
		{"nodes へのリダイレクト", "git log > nodes/x.sh", false},
		{"サブシェル", "(git status)", false},
		{"バックグラウンド", "git status &", false},
		{"if 文", "if true; then git status; fi", false},
		{"否定", "! git status", false},
		{"ヒアドキュメント", "jq . <<EOF\n{}\nEOF", false},
		{"deny が allow より優先", "rm x", false},
		{"クォートで deny を避けられない", `"rm" x`, false},
		{"バックスラッシュで deny を避けられない", `\rm x`, false},
		{"絶対パスで deny を避けられない", "/bin/rm x", false},
		{"サブコマンドの deny", "git status && git push origin main", false},
		{"前方一致しない別コマンド", "gitk", false},
		{"包みの中の許可コマンド", "timeout 5 git status", true},
		{"sh -c の中が全部許可", "sh -c 'git status && jq .'", true},
		{"sh -c の中に許可外が混ざる", "sh -c 'git status; ls'", false},
		{"sh -c の中の deny", "sh -c 'git push origin feature'", false},
		{"包みの中の deny", "env GIT_DIR=x git push origin feature", false},
		{"中身のない包みは許可外", "env", false},
		{"sh -c にスクリプト以外を渡すと許可外", "sh script.sh", false},
		{"env で包むと許可を広げられない", "env LD_PRELOAD=x.so git status", false},
		{"env -S で包むと許可を広げられない", "env -S'jq .' git status", false},
		{"xargs で包むと許可を広げられない", "xargs git status", false},
		{"知らないオプション付きの包みは外さない", "timeout --weird 5 git status", false},
		{"既知のオプション付きの包みは外す", "timeout -s KILL 5 git status", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := f.policy.checkBash(tt.command)
			if (err == nil) != tt.ok {
				t.Fatalf("%q: err = %v, want ok=%v", tt.command, err, tt.ok)
			}
		})
	}
}

func TestCheckBashBareAllowsAnyCommandButDenyStillApplies(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Bash", []string{"Bash(rm *)"})
	if err := f.policy.checkBash("ls -la | wc -l"); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"ls && rm -rf x", `"rm" x`, `\rm x`, "/bin/rm x", "ls | xargs echo && 'rm' -f y",
		"/bin/r[m] x", "r? x", "{rm,x}",
		"sh -c 'rm x'", "bash -lc 'ls && rm x'", "sh -c 'sh -c \"rm x\"'",
		"env FOO=1 rm x", "env -u HOME rm x", "xargs rm", "xargs -n 1 rm", "command rm x",
		"timeout 5 rm x", "timeout -s KILL 5 rm x", "nice -n 5 rm x", "nohup rm x", "exec rm x",
		"time -p rm x", "stdbuf -o L rm x", "env -- rm x",
		"env -S'rm x'", "env --split-string='rm x'", "env -S 'ls; rm x'", "env --weird rm x", "xargs -0 --weird rm",
	} {
		if err := f.policy.checkBash(command); err == nil {
			t.Errorf("%q: deny rule was bypassed under bare Bash", command)
		}
	}
}

func TestParseProjectConfig(t *testing.T) {
	t.Parallel()
	cfg, err := parseProjectConfig([]byte("config-version: v0\nname: x\nnodes:\n  +bash-envs: [GH_TOKEN]\npermissions:\n  deny:\n    - Read(.env*)\n    - Bash(rm *)\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.denyRules) != 2 || !slices.Equal(cfg.Nodes.config.BashEnvs, []string{"GH_TOKEN"}) {
		t.Fatalf("cfg = %+v", cfg)
	}
	for _, bad := range []string{
		"config-version: v0\nname: x\npermisions:\n  deny: [Read(.env)]\n",
		"config-version: v0\nname: x\npermissions:\n  deny: [Glob]\n",
		"name: x\n",
		"config-version: v1\nname: x\n",
		"config-version: v0\nname: x\ndefault_agent:\n  provider: gemini\n",
		"config-version: v0\nname: x\nnodes:\n  +providr: gemini\n",
	} {
		if _, err := parseProjectConfig([]byte(bad)); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
