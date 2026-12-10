package katabira

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type permissionRule struct {
	Tool    string
	Pattern string
	path    *pathPattern
}

type patternBase int

const (
	baseProject patternBase = iota
	baseAbsolute
	baseHome
)

type pathPattern struct {
	raw      string
	base     patternBase
	anyDepth bool
	segments []string
}

type toolPolicy struct {
	projectLexical       string
	projectReal          string
	homeDir              string
	tempRoots            []string
	allow                []permissionRule
	deny                 []permissionRule
	protectedFiles       []string
	selectedProfileInfos []os.FileInfo
}

var builtinDenyTokens = []string{
	"Edit(/katabira.yml)",
	"Edit(/katabira.yaml)",
	"Edit(/nodes/**)",
	"Edit(/.mcp.json)",
	"Edit(/katabira.lock)",
	"Read(/profiles.yml)",
	"Edit(/profiles.yml)",
	"Read(/profiles.yaml)",
	"Edit(/profiles.yaml)",
	"Read(/.katabira/**)",
	"Edit(/.git/**)",
}

func splitRuleList(s string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced ')' in %q", s)
			}
		case depth == 0 && (r == ' ' || r == '\t' || r == '\n'):
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if depth != 0 {
		return nil, fmt.Errorf("unbalanced '(' in %q", s)
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func parseRules(tokens []string, forDeny bool) ([]permissionRule, error) {
	rules := make([]permissionRule, 0, len(tokens))
	for _, token := range tokens {
		rule, err := parseRule(token, forDeny)
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func parseRule(token string, forDeny bool) (permissionRule, error) {
	name, pattern, hasPattern := token, "", false
	if i := strings.IndexByte(token, '('); i >= 0 {
		if !strings.HasSuffix(token, ")") {
			return permissionRule{}, fmt.Errorf("invalid rule %q", token)
		}
		name, pattern, hasPattern = token[:i], token[i+1:len(token)-1], true
		if strings.TrimSpace(pattern) == "" {
			return permissionRule{}, fmt.Errorf("empty pattern in rule %q", token)
		}
	}
	switch name {
	case "Read", "Edit":
		rule := permissionRule{Tool: name, Pattern: pattern}
		if hasPattern {
			p, err := parsePathPattern(pattern, forDeny)
			if err != nil {
				return permissionRule{}, fmt.Errorf("rule %q: %w", token, err)
			}
			rule.path = p
		}
		return rule, nil
	case "Bash":
		return permissionRule{Tool: name, Pattern: pattern}, nil
	case "Write":
		if hasPattern {
			return permissionRule{}, fmt.Errorf("rule %q: use Edit(%s) to limit where Write can write", token, pattern)
		}
	case "Glob", "Grep":
		if hasPattern {
			return permissionRule{}, fmt.Errorf("rule %q: use Read(%s) to limit what %s can see", token, pattern, name)
		}
	case "ReadNodeResult", "WebFetch", "WebSearch":
		if hasPattern {
			return permissionRule{}, fmt.Errorf("rule %q: %s takes no pattern", token, name)
		}
	case "MCP":
		server, tool, ok := strings.Cut(pattern, ":")
		if !hasPattern || !ok || server == "" || tool == "" || strings.Contains(tool, ":") {
			return permissionRule{}, fmt.Errorf("rule %q: MCP requires server:tool or server:*", token)
		}
		if forDeny {
			return permissionRule{}, fmt.Errorf("rule %q: deny supports Read, Edit, and Bash only", token)
		}
		return permissionRule{Tool: name, Pattern: pattern}, nil
	default:
		return permissionRule{}, fmt.Errorf("unknown tool %q in rule %q", name, token)
	}
	if forDeny {
		return permissionRule{}, fmt.Errorf("rule %q: deny supports Read, Edit, and Bash only", token)
	}
	return permissionRule{Tool: name}, nil
}

func parsePathPattern(raw string, forDeny bool) (*pathPattern, error) {
	p := &pathPattern{raw: raw}
	rest := raw
	switch {
	case strings.HasPrefix(rest, "//"):
		p.base, rest = baseAbsolute, rest[2:]
	case strings.HasPrefix(rest, "~/"):
		p.base, rest = baseHome, rest[2:]
	case strings.HasPrefix(rest, "/"):
		rest = rest[1:]
	case strings.HasPrefix(rest, "./"):
		rest = rest[2:]
	default:
		trimmed := strings.TrimSuffix(strings.TrimSuffix(rest, "/**"), "/")
		switch {
		case !strings.Contains(trimmed, "/") && trimmed == strings.TrimSuffix(rest, "/"):
			p.anyDepth = true
		case !strings.Contains(trimmed, "/") && forDeny:
			p.anyDepth = true
		}
	}
	if strings.HasPrefix(raw, "!") {
		return nil, errors.New("negated patterns are not supported")
	}
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" {
		return nil, errors.New("pattern has no path")
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return nil, fmt.Errorf("invalid path segment %q", seg)
		}
		if _, err := path.Match(seg, ""); err != nil {
			return nil, fmt.Errorf("invalid glob %q: %w", seg, err)
		}
		p.segments = append(p.segments, seg)
	}
	return p, nil
}

func (p *pathPattern) matches(segs []string, foldCase bool) bool {
	pat := p.segments
	if foldCase {
		pat = lowerAll(pat)
		segs = lowerAll(segs)
	}
	if !p.anyDepth {
		for end := 1; end <= len(segs); end++ {
			if matchSegments(pat, segs[:end]) {
				return true
			}
		}
		return false
	}
	for start := 0; start < len(segs); start++ {
		for end := start + 1; end <= len(segs); end++ {
			if matchSegments(pat, segs[start:end]) {
				return true
			}
		}
	}
	return false
}

func matchSegments(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if matchSegments(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], segs[0])
	if err != nil || !ok {
		return false
	}
	return matchSegments(pat[1:], segs[1:])
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

func defaultTempRoots() []string {
	return []string{"/tmp", os.TempDir()}
}

func newToolPolicy(project, homeDir string, tempRoots []string, allow, deny []permissionRule) (*toolPolicy, error) {
	lexical, err := filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(lexical)
	if err != nil {
		return nil, err
	}
	builtin, err := builtinDenyRules()
	if err != nil {
		return nil, err
	}
	policy := &toolPolicy{
		projectLexical: lexical,
		projectReal:    real,
		allow:          withResolvedAbsolutePatterns(allow),
		deny:           withResolvedAbsolutePatterns(append(builtin, deny...)),
	}
	if homeDir != "" {
		if resolved, err := filepath.EvalSymlinks(homeDir); err == nil {
			policy.homeDir = resolved
		} else {
			policy.homeDir = filepath.Clean(homeDir)
		}
	}
	for _, root := range tempRoots {
		if root == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		policy.tempRoots = append(policy.tempRoots, resolved)
	}
	return policy, nil
}

func withResolvedAbsolutePatterns(rules []permissionRule) []permissionRule {
	out := slices.Clone(rules)
	for _, rule := range rules {
		if rule.path == nil || rule.path.base != baseAbsolute {
			continue
		}
		if resolved := rule.path.resolvedPrefix(); resolved != nil {
			out = append(out, permissionRule{Tool: rule.Tool, Pattern: rule.Pattern, path: resolved})
		}
	}
	return out
}

func (p *pathPattern) resolvedPrefix() *pathPattern {
	n := 0
	for n < len(p.segments) && !strings.ContainsAny(p.segments[n], "*?[") {
		n++
	}
	if n == 0 {
		return nil
	}
	prefix := "/" + strings.Join(p.segments[:n], "/")
	resolved, err := resolveExisting(prefix)
	if err != nil || resolved == prefix {
		return nil
	}
	segs := strings.Split(strings.TrimPrefix(filepath.ToSlash(resolved), "/"), "/")
	return &pathPattern{raw: p.raw, base: baseAbsolute, segments: append(segs, p.segments[n:]...)}
}

// directoryDenyRule returns a deny rule of tool for every file under dir, by
// its absolute path. A Read rule also denies Edit. katabira uses it for the
// directory that holds all runs of the project, which the built-in
// Read(/.katabira/**) rule covers only when it is the default directory, and
// for plugin directories, so that Skill nodes cannot replace an executable
// that katabira starts.
func directoryDenyRule(tool, dir string) (permissionRule, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return permissionRule{}, err
	}
	var segments []string
	for _, seg := range strings.Split(strings.TrimPrefix(filepath.ToSlash(abs), "/"), "/") {
		if seg != "" {
			segments = append(segments, globEscaper.Replace(seg))
		}
	}
	pattern := "/" + filepath.ToSlash(abs) + "/**"
	return permissionRule{Tool: tool, Pattern: pattern, path: &pathPattern{raw: pattern, base: baseAbsolute, segments: append(segments, "**")}}, nil
}

var globEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)

func builtinDenyRules() ([]permissionRule, error) {
	return parseRules(builtinDenyTokens, true)
}

func (p *toolPolicy) hasTool(names ...string) bool {
	for _, rule := range p.allow {
		for _, name := range names {
			if rule.Tool == name {
				return true
			}
		}
	}
	return false
}

func resolveExisting(abs string) (string, error) {
	if info, err := os.Lstat(abs); err == nil {
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("%s is a broken symbolic link", abs)
			}
			return "", err
		}
		return resolved, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(abs)
	if parent == abs {
		return abs, nil
	}
	resolvedParent, err := resolveExisting(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(abs)), nil
}

func relSegments(root, target string) ([]string, bool) {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, false
	}
	if rel == "." {
		return nil, true
	}
	return strings.Split(filepath.ToSlash(rel), "/"), true
}

type pathView struct {
	abs         string
	projectSegs []string
	inProject   bool
}

func (p *toolPolicy) views(abs string) ([]pathView, string, error) {
	resolved, err := resolveExisting(abs)
	if err != nil {
		return nil, "", err
	}
	var out []pathView
	for _, candidate := range []struct{ path, root string }{{abs, p.projectLexical}, {resolved, p.projectReal}} {
		segs, in := relSegments(candidate.root, candidate.path)
		out = append(out, pathView{abs: candidate.path, projectSegs: segs, inProject: in})
	}
	return out, resolved, nil
}

func (p *toolPolicy) patternMatches(pat *pathPattern, v pathView, foldCase bool) bool {
	switch pat.base {
	case baseAbsolute:
		return pat.matches(strings.Split(strings.TrimPrefix(filepath.ToSlash(v.abs), "/"), "/"), foldCase)
	case baseHome:
		if p.homeDir == "" {
			return false
		}
		segs, in := relSegments(p.homeDir, v.abs)
		return in && len(segs) > 0 && pat.matches(segs, foldCase)
	default:
		return v.inProject && len(v.projectSegs) > 0 && pat.matches(v.projectSegs, foldCase)
	}
}

func (p *toolPolicy) denied(tools []string, views []pathView) (string, bool) {
	for _, rule := range p.deny {
		if !slices.Contains(tools, rule.Tool) {
			continue
		}
		if rule.path == nil {
			return rule.Tool, true
		}
		for _, v := range views {
			if p.patternMatches(rule.path, v, true) {
				return rule.Tool + "(" + rule.Pattern + ")", true
			}
		}
	}
	return "", false
}

func (p *toolPolicy) checkRead(raw string) (string, error) {
	return p.check(raw, "Read", []string{"Read"})
}

func (p *toolPolicy) checkWrite(raw string) (string, error) {
	return p.check(raw, "Edit", []string{"Read", "Edit"})
}

func (p *toolPolicy) protectProfile(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	resolved, err := resolveExisting(abs)
	if err != nil {
		return err
	}
	p.protectedFiles = append(p.protectedFiles, abs, resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return err
	}
	p.selectedProfileInfos = append(p.selectedProfileInfos, info)
	return nil
}

// isSelectedProfile reports whether abs or its resolved path is a selected
// profile file. It compares file identity as well as paths, so a different
// spelling of the path on a case-insensitive file system or a hard link is
// still recognized.
func (p *toolPolicy) isSelectedProfile(abs, resolved string) bool {
	if slices.Contains(p.protectedFiles, abs) || slices.Contains(p.protectedFiles, resolved) {
		return true
	}
	if len(p.selectedProfileInfos) == 0 {
		return false
	}
	info, err := os.Stat(resolved)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	return slices.ContainsFunc(p.selectedProfileInfos, func(protected os.FileInfo) bool { return os.SameFile(protected, info) })
}

func (p *toolPolicy) check(raw, allowTool string, denyTools []string) (string, error) {
	abs, err := p.absPathFrom(p.projectLexical, raw)
	if err != nil {
		return "", err
	}
	return p.checkPathAllowed(raw, abs, allowTool, denyTools)
}

func (p *toolPolicy) checkPathAllowed(raw, abs, allowTool string, denyTools []string) (string, error) {
	views, resolved, err := p.views(abs)
	if err != nil {
		return "", err
	}
	if p.isSelectedProfile(abs, resolved) {
		return "", fmt.Errorf("%s is a protected profile file", raw)
	}
	if rule, ok := p.denied(denyTools, views); ok {
		return "", fmt.Errorf("%s is denied by %s", raw, rule)
	}
	real := views[1]
	if real.inProject {
		var projectRules []*pathPattern
		for _, rule := range p.allow {
			if rule.Tool == allowTool && rule.path != nil && rule.path.base == baseProject {
				projectRules = append(projectRules, rule.path)
			}
		}
		if len(projectRules) == 0 {
			return resolved, nil
		}
		for _, pat := range projectRules {
			if len(real.projectSegs) > 0 && pat.matches(real.projectSegs, false) {
				return resolved, nil
			}
		}
		return "", fmt.Errorf("%s is outside the paths allowed by %s rules", raw, allowTool)
	}
	for _, root := range p.tempRoots {
		if _, in := relSegments(root, resolved); in {
			return resolved, nil
		}
	}
	for _, rule := range p.allow {
		if rule.Tool != allowTool || rule.path == nil || rule.path.base == baseProject {
			continue
		}
		if p.patternMatches(rule.path, real, false) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("%s is outside the project and temporary directories; allow it with %s(//absolute/path/**) or %s(~/path/**)", raw, allowTool, allowTool)
}

func (p *toolPolicy) displayPath(resolved string) string {
	if segs, in := relSegments(p.projectReal, resolved); in && len(segs) > 0 {
		return strings.Join(segs, "/")
	}
	return resolved
}

// simpleCommand is one simple command of a Bash tool call: its words after
// quote removal, which of them the shell will still expand as patterns, and
// the files its redirections open.
type simpleCommand struct {
	argv           []string
	expandableArgs []bool
	redirects      []simpleRedirect
}

type simpleRedirect struct {
	target string
	write  bool
}

func (p *toolPolicy) checkBash(command string) error {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err != nil {
		return fmt.Errorf("cannot parse command: %w", err)
	}
	if len(file.Stmts) == 0 {
		return errors.New("command is empty")
	}
	var commands []simpleCommand
	for _, stmt := range file.Stmts {
		if err := collectCommands(stmt, &commands); err != nil {
			return err
		}
	}
	for _, c := range commands {
		if err := p.checkCommandDenied(c, 0); err != nil {
			return err
		}
		allowed, err := p.commandAllowed(c.argv, 0)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("command %q is not allowed by this node's Bash rules", strings.Join(c.argv, " "))
		}
	}
	return p.checkBashFileAccess(commands, []string{p.projectLexical}, 0)
}

const maxCommandNesting = 8

var commandWrappers = map[string]bool{
	"timeout": true, "time": true, "nice": true, "nohup": true, "stdbuf": true,
	"command": true, "builtin": true, "xargs": true, "env": true, "exec": true,
}

var allowUnwrappableWrappers = map[string]map[string]bool{
	"timeout": {"-s": true, "--signal": true, "-k": true, "--kill-after": true, "--preserve-status": false, "--foreground": false, "-v": false, "--verbose": false},
	"time":    {"-p": false},
	"nice":    {"-n": true, "--adjustment": true},
	"nohup":   {},
	"stdbuf":  {"-i": true, "-o": true, "-e": true},
	"command": {"-p": false},
	"builtin": {},
}

var commandShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

func (p *toolPolicy) checkCommandDenied(c simpleCommand, depth int) error {
	if depth > maxCommandNesting {
		return errors.New("commands are nested too deeply")
	}
	line := strings.Join(c.argv, " ")
	candidates := []string{line}
	if strings.Contains(c.argv[0], "/") {
		candidates = append(candidates, strings.Join(append([]string{path.Base(c.argv[0])}, c.argv[1:]...), " "))
	}
	for _, rule := range p.deny {
		if rule.Tool != "Bash" {
			continue
		}
		for _, candidate := range candidates {
			if rule.Pattern == "" || commandMatches(rule.Pattern, candidate) {
				return fmt.Errorf("command %q is denied by Bash(%s)", line, rule.Pattern)
			}
		}
	}
	inner, err := denyCheckTargets(c)
	if err != nil {
		return err
	}
	for _, ic := range inner {
		if err := p.checkCommandDenied(ic, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func denyCheckTargets(c simpleCommand) ([]simpleCommand, error) {
	name := path.Base(c.argv[0])
	switch {
	case commandWrappers[name]:
		var targets []simpleCommand
		for i := 1; i < len(c.argv); i++ {
			targets = append(targets, simpleCommand{argv: c.argv[i:], expandableArgs: c.expandableArgs[i:]})
			if name == "env" {
				script, ok := envSplitString(c.argv[i], c.argv[i+1:])
				if ok {
					commands, err := parseScript(name+" -S", script)
					if err != nil {
						return nil, err
					}
					targets = append(targets, commands...)
				}
			}
		}
		return targets, nil
	case commandShells[name]:
		script, found, err := shellScriptArg(c.argv[1:])
		if err != nil || !found {
			return nil, err
		}
		return parseScript(name+" -c", script)
	}
	return nil, nil
}

func envSplitString(arg string, rest []string) (string, bool) {
	switch {
	case arg == "-S" || arg == "--split-string":
		if len(rest) == 0 {
			return "", false
		}
		return rest[0], true
	case strings.HasPrefix(arg, "--split-string="):
		return strings.TrimPrefix(arg, "--split-string="), true
	case strings.HasPrefix(arg, "-S"):
		return strings.TrimPrefix(arg, "-S"), true
	}
	return "", false
}

func (p *toolPolicy) commandAllowed(argv []string, depth int) (bool, error) {
	if depth > maxCommandNesting {
		return false, errors.New("commands are nested too deeply")
	}
	line := strings.Join(argv, " ")
	for _, rule := range p.allow {
		if rule.Tool == "Bash" && (rule.Pattern == "" || commandMatches(rule.Pattern, line)) {
			return true, nil
		}
	}
	inner, err := allowCheckTargets(argv)
	if err != nil || len(inner) == 0 {
		return false, err
	}
	for _, c := range inner {
		ok, err := p.commandAllowed(c, depth+1)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func allowCheckTargets(argv []string) ([][]string, error) {
	name := path.Base(argv[0])
	if flags, ok := allowUnwrappableWrappers[name]; ok {
		rest, ok := stripWrapperOptions(name, flags, argv[1:])
		if !ok || len(rest) == 0 {
			return nil, nil
		}
		return [][]string{rest}, nil
	}
	if commandShells[name] {
		script, found, err := shellScriptArg(argv[1:])
		if err != nil || !found {
			return nil, err
		}
		commands, err := parseScript(name+" -c", script)
		if err != nil {
			return nil, err
		}
		argvs := make([][]string, 0, len(commands))
		for _, c := range commands {
			argvs = append(argvs, c.argv)
		}
		return argvs, nil
	}
	return nil, nil
}

func stripWrapperOptions(name string, flags map[string]bool, args []string) ([]string, bool) {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") && len(args[i]) > 1 {
		if args[i] == "--" {
			i++
			break
		}
		takesValue, known := flags[args[i]]
		if !known {
			return nil, false
		}
		i++
		if takesValue {
			if i >= len(args) {
				return nil, false
			}
			i++
		}
	}
	rest := args[i:]
	if name == "timeout" {
		if len(rest) == 0 {
			return nil, false
		}
		rest = rest[1:]
	}
	return rest, true
}

func parseScript(label, script string) ([]simpleCommand, error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil, fmt.Errorf("cannot parse %s script: %w", label, err)
	}
	var commands []simpleCommand
	for _, stmt := range file.Stmts {
		if err := collectCommands(stmt, &commands); err != nil {
			return nil, fmt.Errorf("%s script: %w", label, err)
		}
	}
	return commands, nil
}

var shellLongOptionsWithValue = map[string]bool{"--rcfile": true, "--init-file": true}

// shellScriptArg finds the script a shell runs from its -c option, following
// POSIX sh option syntax: option groups, -o/+o with a name, then an optional
// "--". found is false when the shell has no -c option. An option it does not
// know makes the script undecidable, which is an error when -c is present.
func shellScriptArg(args []string) (script string, found bool, err error) {
	hasC := false
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" || arg == "-" {
			i++
			break
		}
		if len(arg) < 2 || (arg[0] != '-' && arg[0] != '+') {
			if !hasC && slices.ContainsFunc(args[i:], isShellCOption) {
				return "", true, fmt.Errorf("cannot tell which script the shell runs: %q comes before -c", arg)
			}
			break
		}
		i++
		if strings.HasPrefix(arg, "--") {
			if shellLongOptionsWithValue[arg] {
				i++
				continue
			}
			if !shellLongOptionKnown(arg) {
				if hasC || slices.ContainsFunc(args[i:], isShellCOption) {
					return "", true, fmt.Errorf("cannot tell which script the shell runs with option %q", arg)
				}
				return "", false, nil
			}
			continue
		}
		for _, ch := range arg[1:] {
			switch ch {
			case 'c':
				if arg[0] == '-' {
					hasC = true
				}
			case 'o', 'O':
				i++
			}
		}
	}
	if !hasC {
		return "", false, nil
	}
	if i >= len(args) {
		return "", true, errors.New("shell -c option has no script")
	}
	return args[i], true, nil
}

func shellLongOptionKnown(arg string) bool {
	switch arg {
	case "--norc", "--noprofile", "--login", "--posix", "--noediting", "--restricted", "--verbose":
		return true
	}
	return false
}

func isShellCOption(arg string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsRune(arg[1:], 'c')
}

func collectCommands(stmt *syntax.Stmt, out *[]simpleCommand) error {
	if stmt.Negated || stmt.Background || stmt.Coprocess || stmt.Disown {
		return errors.New("only plain commands joined by &&, ||, ;, and | are allowed")
	}
	var redirects []simpleRedirect
	for _, r := range stmt.Redirs {
		redirect, opensFile, err := validateRedirect(r)
		if err != nil {
			return err
		}
		if opensFile {
			redirects = append(redirects, redirect)
		}
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		if len(cmd.Assigns) > 0 {
			return errors.New("variable assignments are not allowed")
		}
		if len(cmd.Args) == 0 {
			return errors.New("command is empty")
		}
		if hasUnquotedPattern(cmd.Args[0]) {
			return errors.New("command names must not contain unquoted *, ?, [, {, or ~")
		}
		c := simpleCommand{argv: make([]string, 0, len(cmd.Args)), expandableArgs: make([]bool, 0, len(cmd.Args)), redirects: redirects}
		for _, w := range cmd.Args {
			s, err := literalWord(w)
			if err != nil {
				return err
			}
			c.argv = append(c.argv, s)
			c.expandableArgs = append(c.expandableArgs, hasUnquotedPattern(w))
		}
		*out = append(*out, c)
		return nil
	case *syntax.BinaryCmd:
		if len(redirects) > 0 {
			return errors.New("redirections must follow a single command")
		}
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe:
		default:
			return fmt.Errorf("operator %s is not allowed", cmd.Op)
		}
		if err := collectCommands(cmd.X, out); err != nil {
			return err
		}
		return collectCommands(cmd.Y, out)
	default:
		return errors.New("only plain commands joined by &&, ||, ;, and | are allowed")
	}
}

// validateRedirect validates a redirection and returns the file it opens.
// opensFile is false for descriptor duplication and the /dev/null, /dev/stdout
// and /dev/stderr targets, which need no path check.
func validateRedirect(r *syntax.Redirect) (redirect simpleRedirect, opensFile bool, err error) {
	switch r.Op {
	case syntax.DplOut, syntax.DplIn:
		target, err := literalWord(r.Word)
		if err != nil {
			return simpleRedirect{}, false, err
		}
		if target != "-" && strings.Trim(target, "0123456789") != "" {
			return simpleRedirect{}, false, fmt.Errorf("redirect %s%s is not allowed", r.Op, target)
		}
		return simpleRedirect{}, false, nil
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrInOut, syntax.RdrIn:
		target, err := literalWord(r.Word)
		if err != nil {
			return simpleRedirect{}, false, err
		}
		if strings.ContainsAny(target, "*?[") || strings.HasPrefix(target, "~") {
			return simpleRedirect{}, false, fmt.Errorf("redirect target %q must be a plain path", target)
		}
		if target == "/dev/null" || target == "/dev/stdout" || target == "/dev/stderr" {
			return simpleRedirect{}, false, nil
		}
		return simpleRedirect{target: target, write: r.Op != syntax.RdrIn}, true, nil
	default:
		return simpleRedirect{}, false, fmt.Errorf("redirect %s is not allowed", r.Op)
	}
}

// checkBashFileAccess checks the files that commands open through redirections
// and through the operands of pathCheckedCommands. dirs holds every
// directory a command may run in: cd adds its target without dropping the
// previous directory, because cd can fail or run in a pipeline subshell.
// unknownDirectory stands for a directory that cannot be determined.
func (p *toolPolicy) checkBashFileAccess(commands []simpleCommand, dirs []string, depth int) error {
	if depth > maxCommandNesting {
		return errors.New("commands are nested too deeply")
	}
	for _, c := range commands {
		for _, r := range c.redirects {
			if err := p.checkRedirect(dirs, r); err != nil {
				return err
			}
		}
		if path.Base(c.argv[0]) == "cd" {
			var err error
			if dirs, err = p.addCdDirectories(dirs, c); err != nil {
				return err
			}
			continue
		}
		if err := p.checkFileCommand(dirs, c); err != nil {
			return err
		}
		inner, err := denyCheckTargets(c)
		if err != nil {
			return err
		}
		if commandWrappers[path.Base(c.argv[0])] {
			for _, ic := range inner {
				if path.Base(ic.argv[0]) != "cd" {
					continue
				}
				if dirs, err = p.addCdDirectories(dirs, ic); err != nil {
					return err
				}
			}
		}
		if err := p.checkBashFileAccess(inner, slices.Clone(dirs), depth+1); err != nil {
			return err
		}
	}
	return nil
}

const (
	unknownDirectory = ""
	maxCdDirectories = 32
)

// addCdDirectories returns dirs with the directories a cd command may move
// to added, keeping the previous ones. A target that cannot be determined
// adds unknownDirectory. It fails when the candidates exceed
// maxCdDirectories, which keeps a chain of cd commands from growing them
// without bound.
func (p *toolPolicy) addCdDirectories(dirs []string, c simpleCommand) ([]string, error) {
	args, expandable := c.argv[1:], c.expandableArgs[1:]
	for len(args) > 0 && (args[0] == "-L" || args[0] == "-P") {
		args, expandable = args[1:], expandable[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args, expandable = args[1:], expandable[1:]
	}
	next := slices.Clone(dirs)
	add := func(dir string) error {
		if slices.Contains(next, dir) {
			return nil
		}
		if len(next) >= maxCdDirectories {
			return fmt.Errorf("too many directories are possible after cd; use absolute paths")
		}
		next = append(next, dir)
		return nil
	}
	target := "~"
	switch {
	case len(args) == 1 && args[0] != "-" && !expandable[0]:
		target = args[0]
	case len(args) != 0:
		return next, add(unknownDirectory)
	}
	for _, dir := range dirs {
		abs, err := p.absPathFrom(dir, target)
		if err != nil {
			abs = unknownDirectory
		}
		if err := add(abs); err != nil {
			return nil, err
		}
	}
	return next, nil
}

// absPathFrom returns raw as an absolute, cleaned path, resolving a relative
// path from dir and a leading ~ or ~/ from the home directory. A relative
// path cannot be resolved from unknownDirectory.
func (p *toolPolicy) absPathFrom(dir, raw string) (string, error) {
	if raw == "" {
		return "", errors.New("path is empty")
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if p.homeDir == "" {
			return "", errors.New("home directory is unknown")
		}
		raw = filepath.Join(p.homeDir, strings.TrimPrefix(raw, "~"))
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw), nil
	}
	if dir == unknownDirectory {
		return "", fmt.Errorf("cannot tell which directory %q is relative to after cd", raw)
	}
	return filepath.Clean(filepath.Join(dir, raw)), nil
}

func (p *toolPolicy) checkRedirect(dirs []string, r simpleRedirect) error {
	allowTool, denyTools := "Read", []string{"Read"}
	if r.write {
		allowTool, denyTools = "Edit", []string{"Read", "Edit"}
	}
	for _, dir := range dirs {
		abs, err := p.absPathFrom(dir, r.target)
		if err != nil {
			return err
		}
		if _, err := p.checkPathAllowed(r.target, abs, allowTool, denyTools); err != nil {
			return err
		}
	}
	return nil
}

// pathCheckedCommands are the commands whose file operands the Bash tool
// checks against Read and Edit deny rules, the same set Claude Code names for
// its own Bash checks. Other commands can still read or write denied files.
var pathCheckedCommands = map[string]bool{"cat": true, "head": true, "tail": true, "sed": true, "tee": true}

var (
	readDenyTools  = []string{"Read"}
	writeDenyTools = []string{"Read", "Edit"}
)

type pathCandidate struct {
	arg        string
	expandable bool
	denyTools  []string
}

// commandPathCandidates returns the arguments of one call of a
// pathCheckedCommands command that may name files, with the deny rule kinds
// each must pass: Read for files read, Read and Edit for files written. Option
// values other than sed's are included; a value that names no denied file
// passes, so they need no parsing.
func commandPathCandidates(c simpleCommand) ([]pathCandidate, error) {
	name := path.Base(c.argv[0])
	if !pathCheckedCommands[name] {
		return nil, nil
	}
	if name == "sed" {
		return sedPathCandidates(c.argv[1:], c.expandableArgs[1:])
	}
	denyTools := readDenyTools
	if name == "tee" {
		denyTools = writeDenyTools
	}
	var candidates []pathCandidate
	options := true
	for i := 1; i < len(c.argv); i++ {
		arg := c.argv[i]
		switch {
		case arg == "" || arg == "-":
			continue
		case options && arg == "--":
			options = false
			continue
		case options && strings.HasPrefix(arg, "-"):
			if _, value, ok := strings.Cut(arg, "="); ok && value != "" {
				candidates = append(candidates, pathCandidate{arg: value, expandable: c.expandableArgs[i], denyTools: denyTools})
			}
			continue
		}
		candidates = append(candidates, pathCandidate{arg: arg, expandable: c.expandableArgs[i], denyTools: denyTools})
	}
	return candidates, nil
}

// sedLongOptions maps each GNU sed long option to whether it takes a value
// as the next argument when none is given with "=". --in-place takes its
// suffix only with "=".
var sedLongOptions = map[string]bool{
	"--debug": false, "--expression": true, "--file": true, "--follow-symlinks": false,
	"--help": false, "--in-place": false, "--line-length": true, "--null-data": false,
	"--posix": false, "--quiet": false, "--regexp-extended": false, "--sandbox": false,
	"--separate": false, "--silent": false, "--unbuffered": false, "--version": false,
	"--zero-terminated": false,
}

// sedLongOption returns the full name of a GNU sed long option written as
// arg, which may be a unique prefix as getopt_long accepts.
func sedLongOption(arg string) (string, error) {
	if _, ok := sedLongOptions[arg]; ok {
		return arg, nil
	}
	var matches []string
	for name := range sedLongOptions {
		if strings.HasPrefix(name, arg) {
			matches = append(matches, name)
		}
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("sed option %q is unknown or ambiguous", arg)
	}
	return matches[0], nil
}

// sedPathCandidates returns the files a sed call reads or writes: its input
// files (written too with -i or -I), its -f script files, and the targets of
// the r, R, w, and W commands inside its scripts. GNU and BSD sed read some
// options differently (-i and -I take the next argument as a suffix in BSD,
// -l takes a value only in GNU), so when either appears every argument that
// is not an option name, including option values, is checked both as an
// input file and as a script. A long option that is not a GNU sed option or a
// unique prefix of one is an error.
func sedPathCandidates(args []string, expandable []bool) ([]pathCandidate, error) {
	var scripts, files []pathCandidate
	inPlace, scriptGiven, options, ambiguous := false, false, true, false
	var values []pathCandidate
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case options && arg == "--":
			options = false
		case options && strings.HasPrefix(arg, "--"):
			written, value, hasValue := strings.Cut(arg, "=")
			name, err := sedLongOption(written)
			if err != nil {
				return nil, err
			}
			valueExpandable := false
			if !hasValue && sedLongOptions[name] && i+1 < len(args) {
				i++
				value, hasValue, valueExpandable = args[i], true, expandable[i]
			}
			if hasValue {
				values = append(values, pathCandidate{arg: value, expandable: valueExpandable})
			}
			switch name {
			case "--in-place":
				inPlace = true
			case "--expression":
				scriptGiven = true
				scripts = append(scripts, pathCandidate{arg: value})
			case "--file":
				scriptGiven = true
				files = append(files, pathCandidate{arg: value, denyTools: readDenyTools})
			}
		case options && len(arg) > 1 && arg[0] == '-':
			for j := 1; j < len(arg); j++ {
				ch := arg[j]
				if ch == 'i' || ch == 'I' {
					inPlace = true
					if j+1 == len(arg) {
						ambiguous = true
					}
					break
				}
				if ch != 'e' && ch != 'f' && ch != 'l' {
					continue
				}
				value, valueExpandable := arg[j+1:], false
				if value == "" && i+1 < len(args) {
					i++
					value, valueExpandable = args[i], expandable[i]
				}
				values = append(values, pathCandidate{arg: value, expandable: valueExpandable})
				switch ch {
				case 'e':
					scriptGiven = true
					scripts = append(scripts, pathCandidate{arg: value})
				case 'f':
					scriptGiven = true
					files = append(files, pathCandidate{arg: value, denyTools: readDenyTools})
				case 'l':
					scripts = append(scripts, pathCandidate{arg: value})
					ambiguous = true
				}
				break
			}
		case !scriptGiven:
			scriptGiven = true
			scripts = append(scripts, pathCandidate{arg: arg})
			values = append(values, pathCandidate{arg: arg, expandable: expandable[i]})
		default:
			files = append(files, pathCandidate{arg: arg, expandable: expandable[i]})
			values = append(values, pathCandidate{arg: arg, expandable: expandable[i]})
		}
	}
	inputTools := readDenyTools
	if inPlace {
		inputTools = writeDenyTools
	}
	if ambiguous {
		for _, v := range values {
			files = append(files, v)
			scripts = append(scripts, v)
		}
	}
	var candidates []pathCandidate
	for _, f := range files {
		if f.arg == "" || f.arg == "-" {
			continue
		}
		if f.denyTools == nil {
			f.denyTools = inputTools
		}
		candidates = append(candidates, f)
	}
	for _, s := range scripts {
		candidates = append(candidates, sedScriptFileTargets(s.arg)...)
	}
	return candidates, nil
}

var sedFileCommand = regexp.MustCompile(`([rRwW])[ \t]*([^\n;}]+)`)

// sedScriptFileTargets returns every text that follows an r, R, w, or W in a
// sed script, as a file the script may read (r, R) or write (w, W). It does
// not parse the script, so it also returns text from inside regular
// expressions and replacements; such text names no denied file and passes.
func sedScriptFileTargets(script string) []pathCandidate {
	var candidates []pathCandidate
	for _, m := range sedFileCommand.FindAllStringSubmatch(script, -1) {
		target := strings.TrimSpace(m[2])
		if target == "" {
			continue
		}
		denyTools := readDenyTools
		if m[1] == "w" || m[1] == "W" {
			denyTools = writeDenyTools
		}
		candidates = append(candidates, pathCandidate{arg: target, denyTools: denyTools})
	}
	return candidates
}

func (p *toolPolicy) checkFileCommand(dirs []string, c simpleCommand) error {
	candidates, err := commandPathCandidates(c)
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		if err := p.checkPathCandidate(dirs, path.Base(c.argv[0]), candidate); err != nil {
			return err
		}
	}
	return nil
}

func (p *toolPolicy) checkPathCandidate(dirs []string, command string, candidate pathCandidate) error {
	if candidate.expandable {
		switch {
		case strings.Contains(candidate.arg, "["):
			return fmt.Errorf("operand %q of %s must not use [ ] patterns", candidate.arg, command)
		case strings.HasPrefix(candidate.arg, "~") && candidate.arg != "~" && !strings.HasPrefix(candidate.arg, "~/"):
			return fmt.Errorf("operand %q of %s must not use ~user or ~+ expansion", candidate.arg, command)
		case strings.Contains(candidate.arg, "{") && (strings.Contains(candidate.arg, ",") || strings.Contains(candidate.arg, "..")):
			return fmt.Errorf("operand %q of %s must not use brace expansion", candidate.arg, command)
		}
	}
	for _, dir := range dirs {
		abs, err := p.absPathFrom(dir, candidate.arg)
		if err != nil {
			return err
		}
		paths := []string{abs}
		if candidate.expandable {
			pattern := globEscaper.Replace(filepath.Dir(abs)) + string(filepath.Separator) + filepath.Base(abs)
			if !filepath.IsAbs(candidate.arg) {
				base := dir
				if strings.HasPrefix(candidate.arg, "~") {
					base = p.homeDir
				}
				rel := strings.TrimPrefix(strings.TrimPrefix(candidate.arg, "~"), "/")
				pattern = filepath.Join(globEscaper.Replace(base), rel)
			}
			matches, err := filepath.Glob(pattern)
			if err != nil {
				return fmt.Errorf("operand %q of %s: %w", candidate.arg, command, err)
			}
			paths = append(paths, matches...)
		}
		for _, abs := range paths {
			if err := p.checkPathDenied(candidate.arg, abs, candidate.denyTools); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkPathDenied reports whether abs is a selected profile file or matches
// a deny rule of one of denyTools. Unlike checkPathAllowed it does not limit
// abs to the project, temp, and allowed directories.
func (p *toolPolicy) checkPathDenied(raw, abs string, denyTools []string) error {
	views, resolved, err := p.views(abs)
	if err != nil {
		return err
	}
	if p.isSelectedProfile(abs, resolved) {
		return fmt.Errorf("%s is a protected profile file", raw)
	}
	if rule, ok := p.denied(denyTools, views); ok {
		return fmt.Errorf("%s is denied by %s", raw, rule)
	}
	return nil
}

func hasUnquotedPattern(w *syntax.Word) bool {
	for _, part := range w.Parts {
		if lit, ok := part.(*syntax.Lit); ok && strings.ContainsAny(lit.Value, "*?[{~") {
			return true
		}
	}
	return false
}

func literalWord(w *syntax.Word) (string, error) {
	var b strings.Builder
	for _, part := range w.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			b.WriteString(unescapeUnquoted(part.Value))
		case *syntax.SglQuoted:
			if part.Dollar {
				return "", errors.New("$'...' quoting is not allowed")
			}
			b.WriteString(part.Value)
		case *syntax.DblQuoted:
			if part.Dollar {
				return "", errors.New("$\"...\" quoting is not allowed")
			}
			for _, inner := range part.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", errors.New("expansions inside double quotes are not allowed")
				}
				b.WriteString(unescapeDoubleQuoted(lit.Value))
			}
		default:
			return "", errors.New("expansions ($VAR, $(...), `...`, $((...))) are not allowed")
		}
	}
	return b.String(), nil
}

func unescapeUnquoted(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func unescapeDoubleQuoted(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.ContainsRune("$`\"\\\n", rune(s[i+1])) {
			i++
			if s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func commandMatches(pattern, line string) bool {
	if strings.HasSuffix(pattern, ":*") {
		pattern = strings.TrimSuffix(pattern, ":*") + " *"
	}
	if strings.HasSuffix(pattern, " *") && line == strings.TrimSuffix(pattern, " *") {
		return true
	}
	return globString(pattern, line)
}

func globString(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}
