package katabira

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
		"sh -c -- 'rm x'", "sh -o errexit -c 'rm x'", "bash --rcfile x -c 'rm x'", "bash --weird -c 'rm x'",
		"bash -O extglob -c 'rm x'", "bash +O extglob -c 'rm x'",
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

func TestCheckBashFileCommandsHonorDenyRules(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Bash", nil)
	mustWrite(t, filepath.Join(f.project, "profiles.yml"), "profiles: {}\n")
	mustWrite(t, filepath.Join(f.project, "katabira.yml"), "config-version: v0\n")
	mustWrite(t, filepath.Join(f.project, "nodes", "a", "SKILL.md"), "x")
	mustWrite(t, filepath.Join(f.project, "nodes", "a", "references", "guide.md"), "x")
	mustWrite(t, filepath.Join(f.project, ".katabira", "runs", "r", "input.txt"), "x")
	for _, tt := range []struct {
		name    string
		command string
		ok      bool
	}{
		{"cat で profiles.yml を読めない", "cat profiles.yml", false},
		{"head のオプション付きでも読めない", "head -n 5 profiles.yml", false},
		{"tail で run の記録を読めない", "tail .katabira/runs/r/input.txt", false},
		{"絶対パスのコマンド名でも読めない", "/bin/cat profiles.yml", false},
		{"-- の後ろでも読めない", "cat -- profiles.yml", false},
		{"包みの中でも読めない", "timeout 5 cat profiles.yml", false},
		{"env の中でも読めない", "env cat profiles.yml", false},
		{"sh -c の中でも読めない", "sh -c 'cat profiles.yml'", false},
		{"展開されるパターンでも読めない", "cat profil*", false},
		{"ブレース展開は拒否", "cat {profiles,x}.yml", false},
		{"親ディレクトリ経由でも読めない", "cat nodes/../profiles.yml", false},
		{"sed で読めない", "sed -n p profiles.yml", false},
		{"sed --file= の値も照合", "sed --file=profiles.yml x", false},
		{"sed -i で書けない", "sed -i s/a/b/ katabira.yml", false},
		{"sed -i.bak で書けない", "sed -i.bak s/a/b/ katabira.yml", false},
		{"tee で書けない", "echo x | tee nodes/a/x.md", false},
		{"tee -a で書けない", "echo x | tee -a katabira.yml", false},
		{"sed は読み取りなら katabira.yml を扱える", "sed s/a/b/ katabira.yml", true},
		{"katabira.yml は読める", "cat katabira.yml", true},
		{"Skill と同じディレクトリのファイルは読める", "cat nodes/a/references/guide.md", true},
		{"cd した先のファイルは読める", "cd nodes/a && cat references/guide.md", true},
		{"cd した先からの .. も照合", "cd nodes/a && cat ../../profiles.yml", false},
		{"cd した先からの tee も照合", "cd nodes/a && echo x | tee x.md", false},
		{"cd した先からのリダイレクトも照合", "cd nodes/a && echo x > x.md", false},
		{"cd が効かないときの元の場所も照合", "cd nodes | cat profiles.yml", false},
		{"行き先が分からない cd の後の相対パスは拒否", "cd - && cat x.md", false},
		{"行き先が分からない cd の後でも絶対パスは照合できる", "cd - && cat " + filepath.Join(f.project, "katabira.yml"), true},
		{"標準入力の - は照合しない", "cat -", true},
		{"対象外のコマンドは照合しない", "grep x profiles.yml", true},
		{"プロジェクト外でも禁止がなければ読める", "cat " + filepath.Join(f.outside, "x.txt"), true},
		{"入力リダイレクトは従来どおり読めない", "cat < profiles.yml", false},
		{"シェルと解釈が違う [!x] は拒否", "cat profiles.ym[!x]", false},
		{"[!x] で nodes へ書けない", "echo x | tee node[!x]/a/SKILL.md", false},
		{"~user は拒否", "cat ~root/x", false},
		{"~+ は拒否", "cat ~+/profiles.yml", false},
		{"command cd の後も照合", "command cd nodes/a && echo x > SKILL.md", false},
		{"builtin cd の後も照合", "builtin cd nodes/a && cat ../../profiles.yml", false},
		{"sed -I で書けない", "sed -I '' s/a/b/ nodes/a/SKILL.md", false},
		{"sed -i '' は書ける", "sed -i '' s/a/b/ README.md", true},
		{"sed の w で書けない", "sed -n 'w nodes/a/SKILL.md' README.md", false},
		{"sed の r で読めない", "sed 'r profiles.yml' README.md", false},
		{"sed -f のファイルも照合", "sed -f profiles.yml README.md", false},
		{"sed のスクリプト本文はパスではない", "sed 's/profiles.yml/x/' README.md", true},
		{"sed --in-place の省略形でも書けない", "sed --in-pl s/a/b/ katabira.yml", false},
		{"sed --expression の省略形の w も照合", "sed --expr='w nodes/a/SKILL.md' README.md", false},
		{"sed --file の省略形も照合", "sed --fil profiles.yml README.md", false},
		{"sed の知らない長いオプションは拒否", "sed --weird s/a/b/ README.md", false},
		{"sed の曖昧な省略形は拒否", "sed --s s/a/b/ README.md", false},
		{"sed -l の値を取り違えても w を照合", "sed -l 5 'w nodes/a/SKILL.md' README.md", false},
		{"BSD の sed -i '' の後のスクリプトも照合", "sed -i '' 'w nodes/a/SKILL.md' README.md", false},
		{"BSD の sed -i -f の後のスクリプトも照合", "sed -i -f 'w nodes/a/SKILL.md' README.md", false},
		{"BSD の sed -l で入力になる引数も照合", "sed -l s/x/y/ profiles.yml README.md", false},
		{"BSD の sed で -l の値になる引数も照合", "sed -e p -l profiles.yml", false},
		{"sed の正式な長いオプションは通る", "sed --quiet --expression=p README.md", true},
		{"xargs の {} はブレース展開ではない", "ls | xargs -I{} cat {}", true},
		{"bash -O の後の -c も照合", "bash -O extglob -c 'cat profiles.yml'", false},
		{"同じ cd の繰り返しは候補が増えない", strings.Repeat("cd . && ", 40) + "cat katabira.yml", true},
		{"異なる cd の連鎖は上限で拒否", strings.Repeat("cd a && cd b && ", 20) + "cat x", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := f.policy.checkBash(tt.command)
			if (err == nil) != tt.ok {
				t.Fatalf("%q: err = %v, want ok=%v", tt.command, err, tt.ok)
			}
		})
	}
}

func TestShellScriptArg(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		args   []string
		script string
		found  bool
		err    bool
	}{
		{"-c の直後", []string{"-c", "ls"}, "ls", true, false},
		{"-- の後ろ", []string{"-c", "--", "ls"}, "ls", true, false},
		{"-o の値を飛ばす", []string{"-o", "errexit", "-c", "ls"}, "ls", true, false},
		{"まとめたオプション", []string{"-ec", "ls"}, "ls", true, false},
		{"値を取る長いオプション", []string{"--rcfile", "x", "-c", "ls"}, "ls", true, false},
		{"知らない長いオプションと -c", []string{"--weird", "-c", "ls"}, "", true, true},
		{"-c がない", []string{"script.sh"}, "", false, false},
		{"-c のスクリプトがない", []string{"-c"}, "", true, true},
		{"-O の値を飛ばす", []string{"-O", "extglob", "-c", "ls"}, "ls", true, false},
		{"知らない値付きオプションの後の -c", []string{"-X", "v", "-c", "ls"}, "", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			script, found, err := shellScriptArg(tt.args)
			if script != tt.script || found != tt.found || (err != nil) != tt.err {
				t.Fatalf("got (%q, %v, %v), want (%q, %v, err=%v)", script, found, err, tt.script, tt.found, tt.err)
			}
		})
	}
}

func TestRunArtifactsDenyRuleCoversRunsOutsideProject(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Bash Read Edit", nil)
	runs := filepath.Join(f.temp, "a[1]", ".katabira", "runs")
	other := filepath.Join(runs, "other-run", "input.txt")
	mustWrite(t, other, "secret")
	mustWrite(t, filepath.Join(f.temp, "work.txt"), "x")
	rule, err := directoryDenyRule("Read", runs)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := newToolPolicy(f.project, f.home, []string{f.temp}, f.policy.allow, []permissionRule{rule})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.checkRead(other); err == nil {
		t.Error("another run's input was readable")
	}
	if _, err := policy.checkWrite(other); err == nil {
		t.Error("another run's input was writable")
	}
	if err := policy.checkBash("cat " + other); err == nil {
		t.Error("cat read another run's input")
	}
	if _, err := policy.checkRead(filepath.Join(f.temp, "work.txt")); err != nil {
		t.Errorf("other temp files must stay readable: %v", err)
	}
}

func TestToolPolicyProtectsSelectedProfileByIdentity(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Edit", nil)
	profile := filepath.Join(f.temp, "custom.yml")
	mustWrite(t, profile, "profiles: {}\n")
	link := filepath.Join(f.temp, "link.yml")
	if err := os.Link(profile, link); err != nil {
		t.Fatal(err)
	}
	if err := f.policy.protectProfile(profile); err != nil {
		t.Fatal(err)
	}
	if _, err := f.policy.checkRead(link); err == nil {
		t.Fatal("a hard link to the selected profile was readable")
	}
}

func TestBuiltinDenyProtectsGitDirectory(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Read Edit", nil)
	if _, err := f.policy.checkWrite(".git/config"); err == nil {
		t.Error(".git/config was writable")
	}
	if _, err := f.policy.checkRead(".git/config"); err != nil {
		t.Errorf(".git/config must stay readable: %v", err)
	}
}

func TestToolPolicyProtectsPlugins(t *testing.T) {
	t.Parallel()
	f := newPolicyFixture(t, "Bash Read Write Edit", nil)
	plugins := pluginsConfig{InstallPath: "vendor/plugins", Packages: []pluginDeclaration{{Name: "mydev", Local: "dev/mydev"}}}
	rules, err := plugins.executableDenyRules(f.project)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := newToolPolicy(f.project, f.home, []string{f.temp}, f.policy.allow, rules)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(f.project, "katabira.lock")
	installed := filepath.Join(f.project, "vendor", "plugins", "gateway", "v1", "linux_arm64", "katabira-plugin-gateway")
	defaultInstalled := filepath.Join(f.project, ".katabira", "plugins", "gateway", "v1", "linux_arm64", "katabira-plugin-gateway")
	local := filepath.Join(f.project, "dev", "mydev", "katabira-plugin-mydev")
	for _, path := range []string{lock, installed, defaultInstalled, local} {
		mustWrite(t, path, "x")
	}
	for _, path := range []string{lock, installed, defaultInstalled, local} {
		if _, err := policy.checkWrite(path); err == nil {
			t.Errorf("%s was writable with the file tools", path)
		}
		if err := policy.checkBash("echo x > " + path); err == nil {
			t.Errorf("%s was writable with a redirection", path)
		}
		if err := policy.checkBash("tee " + path); err == nil {
			t.Errorf("%s was writable with tee", path)
		}
	}
	for _, path := range []string{installed, defaultInstalled} {
		if _, err := policy.checkRead(path); err == nil {
			t.Errorf("installed plugin %s was readable", path)
		}
	}
	if _, err := policy.checkRead(lock); err != nil {
		t.Errorf("katabira.lock must stay readable: %v", err)
	}
	if _, err := policy.checkWrite(filepath.Join(f.project, "dev", "notes.txt")); err != nil {
		t.Errorf("files next to the local plugin directory must stay writable: %v", err)
	}
}
