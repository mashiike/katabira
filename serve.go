package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fujiwara/ridge"
	"github.com/mashiike/lambroutines"
	"gopkg.in/yaml.v3"
)

type endpointConfig struct {
	Path    string         `yaml:"path"`
	Methods []string       `yaml:"methods"`
	Tag     string         `yaml:"tag"`
	Input   *[]outputField `yaml:"input"`
	Auth    yaml.Node      `yaml:"auth"`
}

// defaultMaxConcurrentRuns is how many webhook runs serve executes at once when
// katabira.yml does not set serve.max-concurrent-runs. The limit is per serve
// process. Requests beyond it are rejected with 429 rather than queued, so
// that a Lambda execution environment is not kept alive by waiting runs.
const defaultMaxConcurrentRuns = 10

// defaultReadTimeout is how long serve waits to read a whole request,
// including its body, when katabira.yml does not set serve.read-timeout.
const defaultReadTimeout = 30 * time.Second

// readHeaderTimeout is how long serve waits for request headers. It is not
// configurable: without it, clients that never finish their headers hold
// connections forever, whatever the deployment's policy.
const readHeaderTimeout = 10 * time.Second

// preparedServer is everything serve needs to answer requests: the validated
// endpoints, how many of their runs may execute at once, and how long a
// request may take to arrive.
type preparedServer struct {
	endpoints         []preparedEndpoint
	maxConcurrentRuns int
	readTimeout       time.Duration
}

type preparedEndpoint struct {
	config        endpointConfig
	plan          *preparedProject
	inputSchema   string
	authenticator endpointAuthenticator
}

// runArtifactsDirectory returns the directory that holds every run of project:
// KATABIRA_RUNS_DIR when set (relative paths are under project), otherwise
// /tmp/.katabira/runs on Lambda and <project>/.katabira/runs elsewhere.
func runArtifactsDirectory(project string) string {
	root := os.Getenv("KATABIRA_RUNS_DIR")
	switch {
	case root == "" && lambroutines.OnLambdaRuntime():
		return filepath.Join(os.TempDir(), ".katabira", "runs")
	case root == "":
		return filepath.Join(project, ".katabira", "runs")
	case !filepath.IsAbs(root):
		return filepath.Join(project, root)
	}
	return root
}

func runDirectory(project, id string) string {
	return filepath.Join(runArtifactsDirectory(project), id)
}

// maxRequestBodyBytes is the largest webhook request body serve reads.
const maxRequestBodyBytes = 10 << 20

// writeFinalRunStatus records the final status of a webhook run in its run.json.
// A failure to write is logged, because the run has already finished.
func writeFinalRunStatus(runDir, id, status, tag string, runErr error) {
	record := map[string]any{"run-format-version": runFormatVersion, "status": status, "tag": tag}
	if runErr != nil {
		record["error"] = runErr.Error()
	}
	if err := writeJSON(filepath.Join(runDir, "run.json"), record); err != nil {
		slog.Error("cannot save webhook result", "run_id", id, "error", err)
	}
}

// recordRunPanic turns a panic in a webhook run into a failed run: it logs the
// stack, marks run.json failed, and returns the error for the run. Without it
// the panic would end the whole serve process and every other run.
func recordRunPanic(runDir, id, tag string, recovered any) error {
	err := fmt.Errorf("run panicked: %v", recovered)
	slog.Error("webhook run panicked", "run_id", id, "error", err, "stack", string(debug.Stack()))
	writeFinalRunStatus(runDir, id, "failed", tag, err)
	return err
}

func prepareServer(ctx context.Context, project, profilesPath, profileName string) (*preparedServer, error) {
	project, err := filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	configPath, err := resolveYAMLPath(project, "katabira")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	cfg, err := parseProjectConfig(data)
	if err != nil {
		return nil, err
	}
	if len(cfg.Endpoints) == 0 {
		return nil, fmt.Errorf("katabira.yml has no endpoints")
	}
	maxConcurrentRuns := defaultMaxConcurrentRuns
	if limit := cfg.Serve.MaxConcurrentRuns; limit != nil {
		if *limit < 1 {
			return nil, fmt.Errorf("serve.max-concurrent-runs must be at least 1")
		}
		maxConcurrentRuns = *limit
	}
	readTimeout := defaultReadTimeout
	if timeout := cfg.Serve.ReadTimeout; timeout != nil {
		if *timeout <= 0 {
			return nil, fmt.Errorf("serve.read-timeout must be positive")
		}
		readTimeout = *timeout
	}
	seen := map[string]bool{}
	var endpoints []preparedEndpoint
	for _, ep := range cfg.Endpoints {
		if ep.Path == "" || !strings.HasPrefix(ep.Path, "/") || strings.ContainsAny(ep.Path, "?#") {
			return nil, fmt.Errorf("invalid endpoint path %q", ep.Path)
		}
		if seen[ep.Path] {
			return nil, fmt.Errorf("duplicate endpoint path %q", ep.Path)
		}
		seen[ep.Path] = true
		if len(ep.Methods) == 0 {
			ep.Methods = []string{http.MethodPost}
		}
		methodSeen := map[string]bool{}
		for _, method := range ep.Methods {
			if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
				return nil, fmt.Errorf("endpoint %s: unsupported method %q", ep.Path, method)
			}
			if methodSeen[method] {
				return nil, fmt.Errorf("endpoint %s: duplicate method %q", ep.Path, method)
			}
			methodSeen[method] = true
		}
		authenticator, err := newEndpointAuthenticator(&ep.Auth)
		if err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", ep.Path, err)
		}
		var schema string
		if ep.Input != nil {
			schema, err = fieldJSONSchema(*ep.Input, "input")
			if err != nil {
				return nil, fmt.Errorf("endpoint %s input: %w", ep.Path, err)
			}
		}
		plan, err := prepareProject(ctx, project, profilesPath, profileName, ep.Tag, "startup")
		if err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", ep.Path, err)
		}
		if err := validateExecutableRefs(plan); err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", ep.Path, err)
		}
		endpoints = append(endpoints, preparedEndpoint{config: ep, plan: plan, inputSchema: schema, authenticator: authenticator})
	}
	return &preparedServer{endpoints: endpoints, maxConcurrentRuns: maxConcurrentRuns, readTimeout: readTimeout}, nil
}

func validateExecutableRefs(plan *preparedProject) error {
	runDir := runDirectory(plan.project, "startup")
	for _, id := range plan.order {
		n := plan.nodes[id]
		_, err := renderNodeTemplate(n.Source, nodeTemplateVars{
			Execute: true,
			RunID:   "startup",
			Selected: func(candidate string) (bool, error) {
				if plan.known[candidate] == nil {
					return false, fmt.Errorf("unknown selected node %q", candidate)
				}
				return plan.nodes[candidate] != nil, nil
			},
			Ref: func(dep string) (string, error) {
				if !slices.Contains(n.Deps, dep) {
					return "", fmt.Errorf("ref %q was not declared during preparation", dep)
				}
				return refValue(runDir, n, dep), nil
			},
		})
		if err != nil {
			return fmt.Errorf("node %s execute template: %w", id, err)
		}
	}
	return nil
}

func serveProject(ctx context.Context, project, profilesPath, profileName, address string) error {
	server, err := prepareServer(ctx, project, profilesPath, profileName)
	if err != nil {
		return err
	}
	var extension *lambroutines.Extension
	if lambroutines.OnLambdaRuntime() {
		extension, err = lambroutines.Start(lambroutines.WithContext(ctx))
		if err != nil {
			return fmt.Errorf("Lambda extension: %w", err)
		}
	}
	var work sync.WaitGroup
	handler := newWebhookHandler(ctx, server, extension, &work)
	if extension != nil {
		ridge.RunWithContext(ctx, address, "/", handler)
	} else if err := listenAndServe(ctx, address, handler, server.readTimeout); err != nil {
		return err
	}
	work.Wait()
	return nil
}

// listenAndServe serves handler on address until ctx is canceled. Unlike
// ridge's local server, it limits how long headers and whole requests may
// take to arrive. On Lambda, ridge receives each request as one event, so
// these limits are not needed there.
func listenAndServe(ctx context.Context, address string, handler http.Handler, readTimeout time.Duration) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	return serveListener(ctx, listener, handler, readTimeout)
}

func serveListener(ctx context.Context, listener net.Listener, handler http.Handler, readTimeout time.Duration) error {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
	}
	shutdownDone := make(chan error, 1)
	go func() {
		<-ctx.Done()
		slog.Info("shutting down local httpd", "address", listener.Addr().String())
		shutdownDone <- srv.Shutdown(context.WithoutCancel(ctx))
	}()
	slog.Info("starting up with local httpd", "address", listener.Addr().String())
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve %s: %w", listener.Addr(), err)
	}
	return <-shutdownDone
}

// newWebhookHandler answers webhook requests and starts each accepted run in
// the background. At most server.maxConcurrentRuns runs execute at once;
// requests beyond that get 429 before a run is created. A slot is taken only
// after the body is read and validated, so a client that sends its body
// slowly cannot hold a slot without starting a run.
func newWebhookHandler(serverCtx context.Context, server *preparedServer, extension *lambroutines.Extension, work *sync.WaitGroup) http.Handler {
	slots := make(chan struct{}, server.maxConcurrentRuns)
	byPath := map[string]preparedEndpoint{}
	for _, ep := range server.endpoints {
		byPath[ep.config.Path] = ep
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var scope *lambroutines.Scope
		if extension != nil {
			scope, _ = extension.StartScope(r.Context())
			defer scope.End()
		}
		ep, ok := byPath[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		allow := strings.Join(append(slices.Clone(ep.config.Methods), http.MethodOptions), ", ")
		w.Header().Set("Allow", allow)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !slices.Contains(ep.config.Methods, r.Method) {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := ep.authenticator.Authenticate(r); err != nil {
			slog.Warn("webhook authentication failed", "path", ep.config.Path, "error", err)
			if errors.Is(err, errAuthUnavailable) {
				w.Header().Set("Retry-After", strconv.Itoa(int(oidcDiscoveryRetry.Seconds())))
				http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("WWW-Authenticate", ep.authenticator.Challenge())
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "invalid request body", http.StatusBadRequest)
			}
			return
		}
		if len(body) == 0 && r.Method == http.MethodGet && ep.inputSchema == "" {
			body = []byte(r.URL.RawQuery)
		}
		if ep.inputSchema != "" {
			if err := validateOutput(ep.inputSchema, body); err != nil {
				http.Error(w, "input: "+err.Error(), http.StatusUnprocessableEntity)
				return
			}
		}
		if serverCtx.Err() != nil {
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			slog.Warn("webhook rejected: too many concurrent runs", "path", ep.config.Path, "max_concurrent_runs", server.maxConcurrentRuns)
			http.Error(w, "too many concurrent runs", http.StatusTooManyRequests)
			return
		}
		slotHandedToRun := false
		defer func() {
			if !slotHandedToRun {
				<-slots
			}
		}()
		id, err := newRunID()
		if err != nil {
			http.Error(w, "cannot create run", http.StatusInternalServerError)
			return
		}
		runDir := runDirectory(ep.plan.project, id)
		if err := os.MkdirAll(filepath.Join(runDir, "nodes"), 0700); err != nil {
			http.Error(w, "cannot create run", http.StatusInternalServerError)
			return
		}
		if err := os.WriteFile(filepath.Join(runDir, "input.txt"), body, 0600); err != nil {
			http.Error(w, "cannot save input", http.StatusInternalServerError)
			return
		}
		if err := writeJSON(filepath.Join(runDir, "run.json"), map[string]any{"run-format-version": runFormatVersion, "status": "accepted", "tag": ep.config.Tag}); err != nil {
			http.Error(w, "cannot save run", http.StatusInternalServerError)
			return
		}
		run := func(runCtx context.Context) (err error) {
			defer func() { <-slots }()
			defer func() {
				if recovered := recover(); recovered != nil {
					err = recordRunPanic(runDir, id, ep.config.Tag, recovered)
				}
			}()
			var output bytes.Buffer
			err = executePreparedProject(runCtx, ep.plan, bytes.NewReader(body), &output, "", id, true)
			status := "success"
			switch {
			case errors.Is(err, errRunCanceled):
				status = "canceled"
				slog.Warn("webhook run canceled", "run_id", id, "error", err)
			case err != nil:
				status = "failed"
				slog.Error("webhook run failed", "run_id", id, "error", err)
			}
			writeFinalRunStatus(runDir, id, status, ep.config.Tag, err)
			return err
		}
		slotHandedToRun = true
		if scope != nil {
			scope.Go(run)
		} else {
			work.Add(1)
			go func() { defer work.Done(); _ = run(serverCtx) }()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"run_id": id, "status": "accepted"})
	})
}
