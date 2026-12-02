package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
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
	projectLexical string
	projectReal    string
	homeDir        string
	tempRoots      []string
	allow          []permissionRule
	deny           []permissionRule
	protectedFiles []string
}

var builtinDenyTokens = []string{
	"Edit(/katabira.yml)",
	"Edit(/katabira.yaml)",
	"Edit(/nodes/**)",
	"Edit(/.mcp.json)",
	"Read(/profiles.yml)",
	"Edit(/profiles.yml)",
	"Read(/profiles.yaml)",
	"Edit(/profiles.yaml)",
	"Read(/.katabira/**)",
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

func (p *toolPolicy) absPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("path is empty")
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if p.homeDir == "" {
			return "", errors.New("home directory is unknown")
		}
		raw = filepath.Join(p.homeDir, strings.TrimPrefix(raw, "~"))
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(p.projectLexical, raw)
	}
	return filepath.Clean(raw), nil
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
	return nil
}

func (p *toolPolicy) check(raw, allowTool string, denyTools []string) (string, error) {
	abs, err := p.absPath(raw)
	if err != nil {
		return "", err
	}
	views, resolved, err := p.views(abs)
	if err != nil {
		return "", err
	}
	if slices.Contains(p.protectedFiles, abs) || slices.Contains(p.protectedFiles, resolved) {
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

func (p *toolPolicy) checkBash(command string) error {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err != nil {
		return fmt.Errorf("cannot parse command: %w", err)
	}
	if len(file.Stmts) == 0 {
		return errors.New("command is empty")
	}
	var commands [][]string
	for _, stmt := range file.Stmts {
		if err := p.collectCommands(stmt, &commands); err != nil {
			return err
		}
	}
	for _, argv := range commands {
		if err := p.checkCommandDenied(argv, 0); err != nil {
			return err
		}
		allowed, err := p.commandAllowed(argv, 0)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("command %q is not allowed by this node's Bash rules", strings.Join(argv, " "))
		}
	}
	return nil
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

func (p *toolPolicy) checkCommandDenied(argv []string, depth int) error {
	if depth > maxCommandNesting {
		return errors.New("commands are nested too deeply")
	}
	line := strings.Join(argv, " ")
	candidates := []string{line}
	if strings.Contains(argv[0], "/") {
		candidates = append(candidates, strings.Join(append([]string{path.Base(argv[0])}, argv[1:]...), " "))
	}
	for _, rule := range p.deny {
		if rule.Tool != "Bash" {
			continue
		}
		for _, c := range candidates {
			if rule.Pattern == "" || commandMatches(rule.Pattern, c) {
				return fmt.Errorf("command %q is denied by Bash(%s)", line, rule.Pattern)
			}
		}
	}
	inner, err := p.denyCheckTargets(argv)
	if err != nil {
		return err
	}
	for _, c := range inner {
		if err := p.checkCommandDenied(c, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (p *toolPolicy) denyCheckTargets(argv []string) ([][]string, error) {
	name := path.Base(argv[0])
	switch {
	case commandWrappers[name]:
		var targets [][]string
		for i := 1; i < len(argv); i++ {
			targets = append(targets, argv[i:])
			if name == "env" {
				script, ok := envSplitString(argv[i], argv[i+1:])
				if ok {
					commands, err := p.parseScript(name+" -S", script)
					if err != nil {
						return nil, err
					}
					targets = append(targets, commands...)
				}
			}
		}
		return targets, nil
	case commandShells[name]:
		script, ok := shellScriptArg(argv[1:])
		if !ok {
			return nil, nil
		}
		return p.parseScript(name+" -c", script)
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
	inner, err := p.allowCheckTargets(argv)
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

func (p *toolPolicy) allowCheckTargets(argv []string) ([][]string, error) {
	name := path.Base(argv[0])
	if flags, ok := allowUnwrappableWrappers[name]; ok {
		rest, ok := stripWrapperOptions(name, flags, argv[1:])
		if !ok || len(rest) == 0 {
			return nil, nil
		}
		return [][]string{rest}, nil
	}
	if commandShells[name] {
		script, ok := shellScriptArg(argv[1:])
		if !ok {
			return nil, nil
		}
		return p.parseScript(name+" -c", script)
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

func (p *toolPolicy) parseScript(label, script string) ([][]string, error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil, fmt.Errorf("cannot parse %s script: %w", label, err)
	}
	var commands [][]string
	for _, stmt := range file.Stmts {
		if err := p.collectCommands(stmt, &commands); err != nil {
			return nil, fmt.Errorf("%s script: %w", label, err)
		}
	}
	return commands, nil
}

func shellScriptArg(args []string) (string, bool) {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
			return "", false
		}
		if !strings.HasPrefix(arg, "--") && strings.Contains(arg[1:], "c") {
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
	}
	return "", false
}

func (p *toolPolicy) collectCommands(stmt *syntax.Stmt, out *[][]string) error {
	if stmt.Negated || stmt.Background || stmt.Coprocess || stmt.Disown {
		return errors.New("only plain commands joined by &&, ||, ;, and | are allowed")
	}
	for _, r := range stmt.Redirs {
		if err := p.checkRedirect(r); err != nil {
			return err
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
		argv := make([]string, 0, len(cmd.Args))
		for _, w := range cmd.Args {
			s, err := literalWord(w)
			if err != nil {
				return err
			}
			argv = append(argv, s)
		}
		*out = append(*out, argv)
		return nil
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe:
		default:
			return fmt.Errorf("operator %s is not allowed", cmd.Op)
		}
		if err := p.collectCommands(cmd.X, out); err != nil {
			return err
		}
		return p.collectCommands(cmd.Y, out)
	default:
		return errors.New("only plain commands joined by &&, ||, ;, and | are allowed")
	}
}

func (p *toolPolicy) checkRedirect(r *syntax.Redirect) error {
	switch r.Op {
	case syntax.DplOut, syntax.DplIn:
		target, err := literalWord(r.Word)
		if err != nil {
			return err
		}
		if target != "-" && strings.Trim(target, "0123456789") != "" {
			return fmt.Errorf("redirect %s%s is not allowed", r.Op, target)
		}
		return nil
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrInOut, syntax.RdrIn:
		target, err := literalWord(r.Word)
		if err != nil {
			return err
		}
		if strings.ContainsAny(target, "*?[") || strings.HasPrefix(target, "~") {
			return fmt.Errorf("redirect target %q must be a plain path", target)
		}
		if target == "/dev/null" || target == "/dev/stdout" || target == "/dev/stderr" {
			return nil
		}
		if r.Op == syntax.RdrIn {
			_, err = p.checkRead(target)
		} else {
			_, err = p.checkWrite(target)
		}
		return err
	default:
		return fmt.Errorf("redirect %s is not allowed", r.Op)
	}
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
