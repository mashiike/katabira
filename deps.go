package katabira

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	githubAPIBase            = "https://api.github.com"
	maxChecksumsFileBytes    = 1 << 20
	maxPluginArchiveBytes    = 512 << 20
	maxPluginExecutableBytes = 512 << 20
	maxReleaseJSONBytes      = 8 << 20
	pluginAssetArchiveExt    = ".tar.gz"
	githubAPIVersionHeader   = "2022-11-28"
)

var (
	pluginAssetOSes   = []string{"darwin", "freebsd", "linux"}
	pluginAssetArches = []string{"386", "amd64", "arm", "arm64", "ppc64le", "riscv64", "s390x"}
)

// githubReleases reads releases and downloads release assets through the
// GitHub REST API. token is sent only to apiBase, including across redirects.
type githubReleases struct {
	apiBase string
	client  *http.Client
	token   string
}

type githubRelease struct {
	Assets []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// githubToken returns GH_TOKEN, then GITHUB_TOKEN, then the token of the
// GitHub CLI. It returns an empty token when none is available, which is
// enough for public repositories.
func githubToken(ctx context.Context, getenv func(string) string) string {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := getenv(name); token != "" {
			return token
		}
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	var exitErr *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.As(err, &exitErr):
		return ""
	case err != nil:
		slog.Warn("cannot read the GitHub CLI token; continuing without a token", "error", err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (g githubReleases) get(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersionHeader)
	if g.token != "" && sameOrigin(rawURL, g.apiBase) {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	client := *g.client
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !sameOrigin(next.URL.String(), g.apiBase) {
			next.Header.Del("Authorization")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if err := resp.Body.Close(); err != nil {
			return nil, fmt.Errorf("GET %s: status %d (close body: %w)", rawURL, resp.StatusCode, err)
		}
		if resp.StatusCode == http.StatusNotFound && g.token == "" {
			return nil, fmt.Errorf("GET %s: not found; a private repository needs GH_TOKEN, GITHUB_TOKEN, or gh auth login", rawURL)
		}
		return nil, fmt.Errorf("GET %s: status %d", rawURL, resp.StatusCode)
	}
	return resp, nil
}

// sameOrigin reports whether two URLs have the same scheme and host,
// including the port.
func sameOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	return ua.Scheme == ub.Scheme && ua.Host == ub.Host
}

func (g githubReleases) release(ctx context.Context, source, version string) (githubRelease, error) {
	match := pluginSourcePattern.FindStringSubmatch(source)
	if match == nil {
		return githubRelease{}, fmt.Errorf("source %q is not github.com/<owner>/<repository>", source)
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s", strings.TrimRight(g.apiBase, "/"), url.PathEscape(match[1]), url.PathEscape(match[2]), url.PathEscape(version))
	resp, err := g.get(ctx, endpoint, "application/vnd.github+json")
	if err != nil {
		return githubRelease{}, err
	}
	var release githubRelease
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxReleaseJSONBytes)).Decode(&release)
	if err := resp.Body.Close(); err != nil {
		return githubRelease{}, err
	}
	if decodeErr != nil {
		return githubRelease{}, fmt.Errorf("release %s %s: %w", source, version, decodeErr)
	}
	return release, nil
}

// download writes the asset to w, failing when it is larger than limit.
func (g githubReleases) download(ctx context.Context, asset githubAsset, w io.Writer, limit int64) (err error) {
	resp, err := g.get(ctx, asset.URL, "application/octet-stream")
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("download %s: %w", asset.Name, err)
	}
	if n > limit {
		return fmt.Errorf("download %s: larger than %d bytes", asset.Name, limit)
	}
	return nil
}

// lockRelease records the sha256 of every platform's asset of a release, read
// from the release's checksum file without downloading the assets.
func (g githubReleases) lockRelease(ctx context.Context, p pluginDeclaration, release githubRelease) (lockedPlugin, error) {
	var checksumAssets []githubAsset
	for _, asset := range release.Assets {
		if asset.Name == "checksums.txt" || strings.HasSuffix(asset.Name, "_checksums.txt") {
			checksumAssets = append(checksumAssets, asset)
		}
	}
	if len(checksumAssets) != 1 {
		return lockedPlugin{}, fmt.Errorf("plugin %s %s: release must have exactly one checksums.txt or *_checksums.txt, found %d", p.Name, p.Version, len(checksumAssets))
	}
	var buf strings.Builder
	if err := g.download(ctx, checksumAssets[0], &buf, maxChecksumsFileBytes); err != nil {
		return lockedPlugin{}, err
	}
	sums, err := parseChecksums(buf.String())
	if err != nil {
		return lockedPlugin{}, fmt.Errorf("plugin %s %s: %s: %w", p.Name, p.Version, checksumAssets[0].Name, err)
	}
	assets := map[string]lockedAsset{}
	for _, asset := range release.Assets {
		platform, ok := pluginAssetPlatform(asset.Name)
		if !ok {
			continue
		}
		if previous, dup := assets[platform]; dup {
			return lockedPlugin{}, fmt.Errorf("plugin %s %s: assets %s and %s both match platform %s", p.Name, p.Version, previous.File, asset.Name, platform)
		}
		sum, ok := sums[asset.Name]
		if !ok {
			return lockedPlugin{}, fmt.Errorf("plugin %s %s: %s has no entry in %s", p.Name, p.Version, asset.Name, checksumAssets[0].Name)
		}
		assets[platform] = lockedAsset{File: asset.Name, SHA256: sum}
	}
	if len(assets) == 0 {
		return lockedPlugin{}, fmt.Errorf("plugin %s %s: release has no asset named *_<os>_<arch>%s", p.Name, p.Version, pluginAssetArchiveExt)
	}
	return lockedPlugin{Name: p.Name, Source: p.Source, Version: p.Version, ChecksumsFile: checksumAssets[0].Name, Assets: assets}, nil
}

// parseChecksums reads sha256sum output: "<hex>  <file>" per line, with an
// optional "*" before the file name for binary mode.
func parseChecksums(text string) (map[string]string, error) {
	sums := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		sum, name, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("malformed line %q", line)
		}
		name = strings.TrimPrefix(strings.TrimSpace(name), "*")
		if decoded, err := hex.DecodeString(sum); err != nil || len(decoded) != sha256.Size {
			return nil, fmt.Errorf("line %q does not start with a sha256", line)
		}
		if _, dup := sums[name]; dup {
			return nil, fmt.Errorf("%s is listed twice", name)
		}
		sums[name] = strings.ToLower(sum)
	}
	return sums, scanner.Err()
}

// pluginAssetPlatform returns os/arch for an asset named *_<os>_<arch>.tar.gz.
func pluginAssetPlatform(name string) (string, bool) {
	base, ok := strings.CutSuffix(name, pluginAssetArchiveExt)
	if !ok {
		return "", false
	}
	parts := strings.Split(base, "_")
	if len(parts) < 3 {
		return "", false
	}
	goos, goarch := parts[len(parts)-2], parts[len(parts)-1]
	if !slices.Contains(pluginAssetOSes, goos) || !slices.Contains(pluginAssetArches, goarch) {
		return "", false
	}
	return goos + "/" + goarch, true
}

// installPlugin downloads the locked asset of platform, checks its sha256,
// and moves the plugin executable, with a marker recording what was verified,
// into its executable directory. The directory appears only once it holds a
// verified executable.
func (g githubReleases) installPlugin(ctx context.Context, project, installPath string, p pluginDeclaration, locked lockedPlugin, platform string, release githubRelease) (err error) {
	lockedAssetEntry, ok := locked.Assets[platform]
	if !ok {
		return fmt.Errorf("plugin %s %s has no asset for %s", p.Name, p.Version, platform)
	}
	idx := slices.IndexFunc(release.Assets, func(a githubAsset) bool { return a.Name == lockedAssetEntry.File })
	if idx < 0 {
		return fmt.Errorf("plugin %s %s: release no longer has %s", p.Name, p.Version, lockedAssetEntry.File)
	}
	root := filepath.Join(project, filepath.FromSlash(installPath))
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := os.RemoveAll(staging); removeErr != nil && err == nil {
			err = removeErr
		}
	}()
	archivePath := filepath.Join(staging, "archive")
	if err := g.downloadVerified(ctx, release.Assets[idx], archivePath, lockedAssetEntry.SHA256); err != nil {
		return fmt.Errorf("plugin %s %s: %w", p.Name, p.Version, err)
	}
	unpacked := filepath.Join(staging, "unpacked")
	if err := os.Mkdir(unpacked, 0o755); err != nil {
		return err
	}
	if err := extractPluginExecutable(archivePath, p.executableName(), unpacked); err != nil {
		return fmt.Errorf("plugin %s %s: %s: %w", p.Name, p.Version, lockedAssetEntry.File, err)
	}
	if err := writeVerifiedMarker(unpacked, pluginVerification{source: p.Source, sha256: lockedAssetEntry.SHA256}); err != nil {
		return err
	}
	dir := pluginExecutableDirectory(project, installPath, p.Name, p.Version, platform)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(unpacked, dir)
}

func (g githubReleases) downloadVerified(ctx context.Context, asset githubAsset, dest, wantSHA256 string) (err error) {
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	hash := sha256.New()
	if err := g.download(ctx, asset, io.MultiWriter(file, hash), maxPluginArchiveBytes); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != wantSHA256 {
		return fmt.Errorf("%s has sha256 %s, but katabira.lock has %s; if the release was replaced on purpose, run katabira deps --update", asset.Name, got, wantSHA256)
	}
	return nil
}

// extractPluginExecutable copies the regular file named executable at the
// archive root into dir with mode 0755. Other entries are ignored, so an
// archive can never write outside dir.
func extractPluginExecutable(archivePath, executable, dir string) (err error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("archive has no %s at its root", executable)
		}
		if err != nil {
			return err
		}
		if path.Clean(strings.TrimPrefix(header.Name, "./")) != executable {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s in the archive is not a regular file", executable)
		}
		if header.Size > maxPluginExecutableBytes {
			return fmt.Errorf("%s is larger than %d bytes", executable, maxPluginExecutableBytes)
		}
		return writeExecutable(filepath.Join(dir, executable), reader, header.Size)
	}
}

func writeExecutable(dest string, r io.Reader, size int64) (err error) {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	if _, err := io.CopyN(out, r, size); err != nil {
		return err
	}
	return os.Chmod(dest, 0o755)
}

// depsOptions holds the inputs of deps that tests replace: the GitHub API and
// the token lookup.
type depsOptions struct {
	platforms []string
	updates   []string
	apiBase   string
	client    *http.Client
	token     func(context.Context) string
}

// resolveAndInstallPlugins resolves the declared plugins into katabira.lock
// and installs their executables for the requested platforms.
func resolveAndInstallPlugins(ctx context.Context, project string, opts depsOptions, stdout io.Writer) error {
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	cfg, err := loadProjectConfig(project)
	if err != nil {
		return err
	}
	for _, name := range opts.updates {
		if _, ok := cfg.Plugins.lookup(name); !ok {
			return fmt.Errorf("--update %s: no such plugin in katabira.yml", name)
		}
	}
	platforms := opts.platforms
	if len(platforms) == 0 {
		platforms = []string{currentPlatform()}
	}
	for _, platform := range platforms {
		goos, goarch, ok := strings.Cut(platform, "/")
		if !ok || !slices.Contains(pluginAssetOSes, goos) || !slices.Contains(pluginAssetArches, goarch) {
			return fmt.Errorf("--platform %q must be <os>/<arch>, such as linux/arm64", platform)
		}
	}
	previous, err := readPluginLock(project)
	if err != nil && !errors.Is(err, errPluginLockMissing) {
		return err
	}
	declarationHash, err := cfg.Plugins.declarationHash()
	if err != nil {
		return err
	}
	gh := githubReleases{apiBase: opts.apiBase, client: opts.client}
	tokenLoaded := false
	lock := pluginLock{LockVersion: pluginLockVersion, DeclarationHash: declarationHash}
	for _, p := range cfg.Plugins.Packages {
		if p.isLocal() {
			lock.Plugins = append(lock.Plugins, lockedPlugin{Name: p.Name, Local: p.Local})
			if _, err := fmt.Fprintf(stdout, "%s: local plugin %s (not downloaded or checksummed)\n", p.Name, p.Local); err != nil {
				return err
			}
			continue
		}
		update := slices.Contains(opts.updates, p.Name)
		locked, ok := previous.lookup(p.Name)
		reuse := ok && !update && locked.Source == p.Source && locked.Version == p.Version
		var release githubRelease
		releaseLoaded := false
		loadRelease := func() error {
			if releaseLoaded {
				return nil
			}
			if !tokenLoaded {
				gh.token = opts.token(ctx)
				tokenLoaded = true
			}
			loaded, err := gh.release(ctx, p.Source, p.Version)
			if err != nil {
				return err
			}
			release, releaseLoaded = loaded, true
			return nil
		}
		if !reuse {
			if err := loadRelease(); err != nil {
				return err
			}
			if locked, err = gh.lockRelease(ctx, p, release); err != nil {
				return err
			}
		}
		lock.Plugins = append(lock.Plugins, locked)
		for _, platform := range platforms {
			dir := pluginExecutableDirectory(project, cfg.Plugins.installPath(), p.Name, p.Version, platform)
			if !update {
				installed, err := installedAsLocked(dir, p, locked, platform)
				if err != nil {
					return err
				}
				if installed {
					continue
				}
			}
			if err := loadRelease(); err != nil {
				return err
			}
			if err := gh.installPlugin(ctx, project, cfg.Plugins.installPath(), p, locked, platform, release); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(stdout, "%s: installed %s %s for %s\n", p.Name, p.Source, p.Version, platform); err != nil {
				return err
			}
		}
	}
	return writePluginLock(project, lock)
}

func newDepsOptions(platforms, updates []string) depsOptions {
	return depsOptions{
		platforms: platforms,
		updates:   updates,
		apiBase:   githubAPIBase,
		client:    &http.Client{Timeout: 5 * time.Minute},
		token:     func(ctx context.Context) string { return githubToken(ctx, os.Getenv) },
	}
}
