package katabira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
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
	Path       string                  `yaml:"path"`
	Methods    []string                `yaml:"methods"`
	Tag        string                  `yaml:"tag"`
	Input      *[]outputField          `yaml:"input"`
	Auth       yaml.Node               `yaml:"auth"`
	Invocation string                  `yaml:"invocation"`
	Response   *endpointResponseConfig `yaml:"response"`
}

// endpointResponseConfig is an endpoint's response setting: a body template
// rendered for each request and its content type, both required. An endpoint
// without one answers with an empty body.
type endpointResponseConfig struct {
	ContentType string `yaml:"content-type"`
	Body        string `yaml:"body"`
}

const (
	invocationSync  = "sync"
	invocationAsync = "async"
)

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
// endpoints, how many of their runs may execute at once, how long a request
// may take to arrive, and the queue that async runs go through when the
// profile selects one (both nil for in-memory runs).
type preparedServer struct {
	endpoints         []preparedEndpoint
	maxConcurrentRuns int
	readTimeout       time.Duration
	cloudTasks        *cloudTasksRunDelivery
	sqs               *sqsRunQueue

	slotsOnce sync.Once
	slots     chan struct{}
}

// runSlots returns the execution slots that webhook runs and queue
// deliveries share: one buffered place for each of maxConcurrentRuns.
func (s *preparedServer) runSlots() chan struct{} {
	s.slotsOnce.Do(func() { s.slots = make(chan struct{}, s.maxConcurrentRuns) })
	return s.slots
}

// deliveredRuns returns the runs executing in this process when async runs
// go through a queue that delivers them back, or nil for in-memory runs.
func (s *preparedServer) deliveredRuns() *deliveredRuns {
	switch {
	case s.cloudTasks != nil:
		return &s.cloudTasks.deliveredRuns
	case s.sqs != nil:
		return &s.sqs.deliveredRuns
	}
	return nil
}

type preparedEndpoint struct {
	config        endpointConfig
	plan          *preparedProject
	inputSchema   string
	authenticator endpointAuthenticator
}

// runArtifactsDirectory returns the directory that holds every run of project:
// run.store when it is a local path, then KATABIRA_RUNS_DIR when set
// (relative paths are under project), otherwise /tmp/.katabira/runs on Lambda
// and <project>/.katabira/runs elsewhere. With an object storage run.store it
// is the local working copy of the runs.
func runArtifactsDirectory(project string) string {
	if dir := localRunStore(project); dir != "" {
		return dir
	}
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

// writeFinalRunStatus records the final status of a webhook run in its run.json
// and copies it to store. A failure to write is logged, because the run has
// already finished.
func writeFinalRunStatus(store runStore, runDir, id, status, tag string, runErr error) {
	record := map[string]any{"run-format-version": runFormatVersion, "status": status, "tag": tag}
	if runErr != nil {
		record["error"] = runErr.Error()
	}
	if err := writeJSON(filepath.Join(runDir, "run.json"), record); err != nil {
		slog.Error("cannot save webhook result", "run_id", id, "error", err)
		return
	}
	if err := syncRunRecords(context.Background(), store, runDir, "run.json"); err != nil {
		slog.Error("cannot save webhook result", "run_id", id, "error", err)
	}
}

// recordRunPanic turns a panic in a webhook run into a failed run: it logs the
// stack and marks run.json failed. Without it the panic would end the whole
// serve process and every other run.
func recordRunPanic(store runStore, runDir, id, tag string, recovered any) {
	err := fmt.Errorf("run panicked: %v", recovered)
	slog.Error("webhook run panicked", "run_id", id, "error", err, "stack", string(debug.Stack()))
	writeFinalRunStatus(store, runDir, id, "failed", tag, err)
}

func prepareServer(ctx context.Context, project, profilesPath, profileName string) (*preparedServer, error) {
	project, err := filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	cfg, err := loadProjectConfig(project)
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
	prepared := false
	defer func() {
		if !prepared {
			(&preparedServer{endpoints: endpoints}).close()
		}
	}()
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
		plan, err := prepareProject(ctx, project, profilesPath, profileName, ep.Tag, schema, "startup", true)
		if err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", ep.Path, err)
		}
		plan.endpoint = ep.Path
		endpoints = append(endpoints, preparedEndpoint{plan: plan})
		if err := validateExecutableRefs(plan); err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", ep.Path, err)
		}
		if ep.Invocation == "" {
			ep.Invocation = invocationAsync
		}
		if err := validateEndpointInvocationAndResponse(ep, plan); err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", ep.Path, err)
		}
		endpoints[len(endpoints)-1] = preparedEndpoint{config: ep, plan: plan, inputSchema: schema, authenticator: authenticator}
	}
	endpointPaths := make([]string, 0, len(endpoints))
	for _, ep := range endpoints {
		endpointPaths = append(endpointPaths, ep.config.Path)
	}
	profile, runTimeout := endpoints[0].plan.profile, endpoints[0].plan.cfg.Run.Timeout
	queue, err := prepareAsyncQueue(&profile.Config.Async, endpointPaths, runTimeout)
	if err != nil {
		return nil, fmt.Errorf("profile %q: %w", profile.Name, err)
	}
	prepared = true
	return &preparedServer{endpoints: endpoints, maxConcurrentRuns: maxConcurrentRuns, readTimeout: readTimeout, cloudTasks: queue.cloudTasks, sqs: queue.sqs}, nil
}

// close stops the plugins started for every endpoint.
func (s *preparedServer) close() {
	for _, ep := range s.endpoints {
		ep.plan.profile.closeProviders()
	}
}

func validateExecutableRefs(plan *preparedProject) error {
	runDir := runDirectory(plan.project, "startup")
	for _, id := range plan.order {
		n := plan.nodes[id]
		_, err := renderNodeTemplate(n.Source, nodeTemplateVars{
			Kind:         n.Kind,
			Execute:      true,
			Placeholders: true,
			RunID:        "startup",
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
			Output: func(dep string) (any, error) {
				if !slices.Contains(n.Deps, dep) {
					return nil, fmt.Errorf("output %q was not declared during preparation", dep)
				}
				return outputPlaceholder(plan.nodes[dep].Schema)
			},
			Input: func() (any, error) { return outputPlaceholder(plan.inputSchema) },
		})
		if err != nil {
			return fmt.Errorf("node %s execute template: %w", id, err)
		}
	}
	return nil
}

// validateEndpointInvocationAndResponse checks an endpoint's invocation and
// response settings at startup, rendering a non-empty response.body once with
// placeholder values so that unknown nodes and fields fail before serving.
func validateEndpointInvocationAndResponse(ep endpointConfig, plan *preparedProject) error {
	if ep.Invocation != invocationSync && ep.Invocation != invocationAsync {
		return fmt.Errorf("invocation must be %s or %s, got %q", invocationSync, invocationAsync, ep.Invocation)
	}
	if ep.Response == nil {
		return nil
	}
	if ep.Response.Body == "" {
		return fmt.Errorf("response.body is required when response is set; omit response for an empty body")
	}
	if ep.Response.ContentType == "" {
		return fmt.Errorf("response.content-type is required when response is set")
	}
	mediaType, _, err := mime.ParseMediaType(ep.Response.ContentType)
	if err != nil {
		return fmt.Errorf("response.content-type: %w", err)
	}
	if !strings.Contains(mediaType, "/") {
		return fmt.Errorf("response.content-type: %q is not a type/subtype media type", ep.Response.ContentType)
	}
	requireSelectedNode := func(function, id string) error {
		if ep.Invocation == invocationAsync {
			return fmt.Errorf("%s(%q) is not available in an async response: the run has not finished when it is sent", function, id)
		}
		if plan.known[id] == nil {
			return fmt.Errorf("unknown %s %q", function, id)
		}
		if plan.nodes[id] == nil {
			return fmt.Errorf("%s %q is not selected by this endpoint", function, id)
		}
		return nil
	}
	_, err = renderEndpointResponseTemplate(ep.Response.Body, endpointResponseTemplateVars{
		Placeholders: true,
		RunID:        "startup",
		Output: func(id string) (any, error) {
			if err := requireSelectedNode("output", id); err != nil {
				return nil, err
			}
			return outputPlaceholder(plan.nodes[id].Schema)
		},
		Status: func(id string) (string, error) {
			if err := requireSelectedNode("status", id); err != nil {
				return "", err
			}
			return "success", nil
		},
	})
	if err != nil {
		return fmt.Errorf("response.body: %w", err)
	}
	return nil
}

// endpointResponse renders what an endpoint answers for an accepted async run
// or a successful sync run: an empty body without a response setting,
// otherwise the endpoint's response.body and content-type. results holds the
// run's node results and is nil for an async endpoint, whose body cannot use
// output or status.
func endpointResponse(ep preparedEndpoint, id string, results map[string]nodeResult) (string, []byte, error) {
	if ep.config.Response == nil {
		return "", nil, nil
	}
	resultOf := func(function, node string) (nodeResult, error) {
		result, ok := results[node]
		if !ok {
			return nodeResult{}, fmt.Errorf("%s %q has no result in this run", function, node)
		}
		return result, nil
	}
	body, err := renderEndpointResponseTemplate(ep.config.Response.Body, endpointResponseTemplateVars{
		RunID: id,
		Output: func(node string) (any, error) {
			result, err := resultOf("output", node)
			if err != nil {
				return nil, err
			}
			if result.Status != "success" {
				return nil, fmt.Errorf("output %q has no successful result in this run (status %s)", node, result.Status)
			}
			return decodeOutputValue(ep.plan.nodes[node].Schema, result.Output)
		},
		Status: func(node string) (string, error) {
			result, err := resultOf("status", node)
			if err != nil {
				return "", err
			}
			return result.Status, nil
		},
	})
	if err != nil {
		return "", nil, err
	}
	return ep.config.Response.ContentType, []byte(body), nil
}

func writeEndpointResponse(w http.ResponseWriter, code int, contentType string, body []byte) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.WriteHeader(code)
	if _, err := w.Write(body); err != nil {
		slog.Warn("cannot write webhook response", "error", err)
	}
}

func serveProject(ctx context.Context, project, profilesPath, profileName, address string) error {
	server, err := prepareServer(ctx, project, profilesPath, profileName)
	if err != nil {
		return err
	}
	defer server.close()
	var extension *lambroutines.Extension
	if lambroutines.OnLambdaRuntime() {
		extension, err = lambroutines.Start(lambroutines.WithContext(ctx))
		if err != nil {
			return fmt.Errorf("lambda extension: %w", err)
		}
	}
	var work sync.WaitGroup
	if server.cloudTasks != nil {
		if err := server.cloudTasks.connect(ctx); err != nil {
			return err
		}
	}
	if server.sqs != nil {
		if err := server.sqs.connect(ctx); err != nil {
			return err
		}
	}
	handler := newWebhookHandler(ctx, server, &work, newAsyncRunSubmitter(ctx, server, &work))
	if extension != nil {
		handler = withLambdaScope(extension, handler)
	}
	switch {
	case extension != nil && server.sqs != nil && ridge.AsLambdaHandler():
		if err := runLambdaWithSQS(ctx, server, &work, handler); err != nil {
			return err
		}
	case extension != nil:
		ridge.RunWithContext(ctx, address, "/", handler)
	default:
		if server.sqs != nil {
			work.Add(1)
			go func() {
				defer work.Done()
				server.sqs.poll(ctx, server, &work)
			}()
		}
		if err := listenAndServe(ctx, address, handler, server.readTimeout); err != nil {
			return err
		}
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

type acceptedRun struct {
	id        string
	endpoint  string
	mediaType string
	body      []byte
	// requestHost is the Host of the webhook request that accepted the run.
	// Cloud Tasks on Cloud Run without async.url delivers the run to it.
	requestHost string
}

// asyncRunSubmitter hands accepted async runs to what executes them: this
// process (in-memory) or Cloud Tasks, which delivers them back to serve.
type asyncRunSubmitter interface {
	// executesOnSubmit reports whether submit starts the run in this process,
	// so that the webhook takes an execution slot for it before the run is
	// created. When false, the run takes a slot where it is delivered.
	executesOnSubmit() bool
	// checkSubmittable returns an error when submit could never take job.
	// The webhook calls it before creating the run.
	checkSubmittable(job acceptedRun) error
	// submit takes ownership of release on success and calls it when it no
	// longer needs the execution slot. On error the caller also calls release,
	// which returns the slot at most once.
	submit(ctx context.Context, job acceptedRun, release func()) error
}

func (s *preparedServer) endpoint(path string) (preparedEndpoint, bool) {
	for _, ep := range s.endpoints {
		if ep.config.Path == path {
			return ep, true
		}
	}
	return preparedEndpoint{}, false
}

func executeAcceptedRun(ctx context.Context, ep preparedEndpoint, job acceptedRun) (status string, results map[string]nodeResult) {
	runDir := runDirectory(ep.plan.project, job.id)
	defer func() {
		if recovered := recover(); recovered != nil {
			recordRunPanic(ep.plan.store, runDir, job.id, ep.config.Tag, recovered)
			status, results = "failed", nil
		}
	}()
	results, err := executePreparedProject(ctx, ep.plan, job.body, job.mediaType, io.Discard, "", job.id, true)
	status = "success"
	switch {
	case errors.Is(err, errRunCanceled):
		status = "canceled"
		slog.Warn("webhook run canceled", "run_id", job.id, "error", err)
	case err != nil:
		status = "failed"
		slog.Error("webhook run failed", "run_id", job.id, "error", err)
	}
	writeFinalRunStatus(ep.plan.store, runDir, job.id, status, ep.config.Tag, err)
	return status, results
}

// newAsyncRunSubmitter returns the submitter the profile selects: the Cloud
// Tasks delivery when it has one, otherwise in-memory execution.
func newAsyncRunSubmitter(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup) asyncRunSubmitter {
	if server.cloudTasks != nil {
		return server.cloudTasks
	}
	if server.sqs != nil {
		return server.sqs
	}
	return newInMemorySubmitter(serverCtx, server, work)
}

// inMemorySubmitter executes each async run in this process: in a
// goroutine with the server context, or with the lambroutines scope of the
// request on Lambda.
type inMemorySubmitter func(ctx context.Context, job acceptedRun, release func()) error

func newInMemorySubmitter(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup) inMemorySubmitter {
	return func(ctx context.Context, job acceptedRun, release func()) error {
		ep, ok := server.endpoint(job.endpoint)
		if !ok {
			return fmt.Errorf("unknown run endpoint %q", job.endpoint)
		}
		run := func(ctx context.Context) error {
			defer release()
			if status, _ := executeAcceptedRun(ctx, ep, job); status != "success" {
				return fmt.Errorf("webhook run %s %s", job.id, status)
			}
			return nil
		}
		if scope, ok := lambroutines.ScopeFromContext(ctx); ok {
			scope.Go(run)
		} else {
			work.Add(1)
			go func() {
				defer work.Done()
				_ = run(serverCtx)
			}()
		}
		return nil
	}
}

func (s inMemorySubmitter) executesOnSubmit() bool { return true }

func (s inMemorySubmitter) checkSubmittable(acceptedRun) error { return nil }

func (s inMemorySubmitter) submit(ctx context.Context, job acceptedRun, release func()) error {
	return s(ctx, job, release)
}

// checkRunInput checks a request body against its endpoint's input: with an
// input schema the body must be JSON, labeled as JSON, matching the schema;
// without one, a body labeled as JSON must be valid JSON. On failure it
// returns the HTTP status to answer and an error whose text is the response.
func checkRunInput(ep preparedEndpoint, mediaType string, body []byte) (int, error) {
	switch {
	case ep.inputSchema != "":
		if !isJSONMediaType(mediaType) {
			return http.StatusUnsupportedMediaType, errors.New("input must be sent as application/json")
		}
		if !json.Valid(body) {
			return http.StatusUnprocessableEntity, errors.New("input is not valid JSON")
		}
		if err := validateOutput(ep.inputSchema, body); err != nil {
			return http.StatusUnprocessableEntity, fmt.Errorf("input: %w", err)
		}
		if _, err := decodeInputValue(ep.inputSchema, mediaType, body); err != nil {
			return http.StatusUnprocessableEntity, err
		}
	case isJSONMediaType(mediaType):
		if !json.Valid(body) {
			return http.StatusBadRequest, errors.New("input is not valid JSON")
		}
	}
	return 0, nil
}

// saveAcceptedRun creates the run directory with the request body as
// input.txt and run.json marking the run accepted, and copies both to store.
func saveAcceptedRun(ctx context.Context, store runStore, runDir string, body []byte, tag string) error {
	if err := os.MkdirAll(filepath.Join(runDir, "nodes"), 0700); err != nil {
		return fmt.Errorf("create run directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "input.txt"), body, 0600); err != nil {
		return fmt.Errorf("save input: %w", err)
	}
	if err := writeJSON(filepath.Join(runDir, "run.json"), map[string]any{"run-format-version": runFormatVersion, "status": "accepted", "tag": tag}); err != nil {
		return fmt.Errorf("save run.json: %w", err)
	}
	return syncRunRecords(ctx, store, runDir, "input.txt", "run.json")
}

func withLambdaScope(extension *lambroutines.Extension, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scope, ctx := extension.StartScope(r.Context())
		defer scope.End()
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

// newWebhookHandler takes an execution slot only after reading and validating
// the request body, for a sync run or an async run that submitter executes in
// this process. Requests beyond the limit get 429 before a run is created.
// With Cloud Tasks it also serves the deliveries at the queue's URL path,
// which share the execution slots.
func newWebhookHandler(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup, submitter asyncRunSubmitter) http.Handler {
	slots := server.runSlots()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d := server.cloudTasks; d != nil && r.URL.Path == d.deliveryPath {
			d.serveDelivery(serverCtx, w, r, server, work)
			return
		}
		ep, ok := server.endpoint(r.URL.Path)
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
		mediaType := inputMediaType(r.Header.Get("Content-Type"))
		if len(body) == 0 && r.Method == http.MethodGet && ep.inputSchema == "" {
			body = []byte(r.URL.RawQuery)
			mediaType = ""
		}
		if code, err := checkRunInput(ep, mediaType, body); err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		if serverCtx.Err() != nil {
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}
		release := func() {}
		if ep.config.Invocation == invocationSync || submitter.executesOnSubmit() {
			select {
			case slots <- struct{}{}:
			default:
				slog.Warn("webhook rejected: too many concurrent runs", "path", ep.config.Path, "max_concurrent_runs", server.maxConcurrentRuns)
				http.Error(w, "too many concurrent runs", http.StatusTooManyRequests)
				return
			}
			release = sync.OnceFunc(func() { <-slots })
		}
		slotHandedToRun := false
		defer func() {
			if !slotHandedToRun {
				release()
			}
		}()
		id, err := newRunID()
		if err != nil {
			http.Error(w, "cannot create run", http.StatusInternalServerError)
			return
		}
		var acceptedType string
		var acceptedBody []byte
		if ep.config.Invocation == invocationAsync {
			acceptedType, acceptedBody, err = endpointResponse(ep, id, nil)
			if err != nil {
				slog.Error("cannot render webhook response", "path", ep.config.Path, "error", err)
				http.Error(w, "cannot render response", http.StatusInternalServerError)
				return
			}
		}
		job := acceptedRun{id: id, endpoint: ep.config.Path, mediaType: mediaType, body: body, requestHost: r.Host}
		if ep.config.Invocation == invocationAsync {
			if err := submitter.checkSubmittable(job); err != nil {
				slog.Warn("webhook rejected: cannot submit run", "path", ep.config.Path, "error", err)
				if errors.Is(err, errRunTooLargeForQueue) {
					http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
					return
				}
				if errors.Is(err, errInvalidDeliveryHost) {
					http.Error(w, "invalid host", http.StatusBadRequest)
					return
				}
				http.Error(w, "cannot submit run", http.StatusInternalServerError)
				return
			}
		}
		if d := server.deliveredRuns(); d != nil && ep.config.Invocation == invocationSync {
			if !d.startExecuting(id) {
				slog.Error("sync run ID is already executing", "run_id", id)
				http.Error(w, "cannot create run", http.StatusInternalServerError)
				return
			}
			defer d.finishExecuting(id)
		}
		runDir := runDirectory(ep.plan.project, id)
		if err := saveAcceptedRun(r.Context(), ep.plan.store, runDir, body, ep.config.Tag); err != nil {
			slog.Error("cannot save webhook run", "run_id", id, "error", err)
			http.Error(w, "cannot save run", http.StatusInternalServerError)
			return
		}
		if ep.config.Invocation == invocationSync {
			slotHandedToRun = true
			work.Add(1)
			status, results := func() (string, map[string]nodeResult) {
				defer work.Done()
				defer release()
				return executeAcceptedRun(serverCtx, ep, job)
			}()
			writeSyncRunResponse(w, ep, id, status, results)
			return
		}
		if err := submitter.submit(r.Context(), job, release); err != nil {
			slog.Error("cannot submit webhook run", "run_id", id, "error", err)
			if d := server.deliveredRuns(); d != nil {
				d.recordSubmitFailure(ep.plan.store, runDir, id, ep.config.Tag, err)
			} else {
				writeFinalRunStatus(ep.plan.store, runDir, id, "failed", ep.config.Tag, err)
			}
			http.Error(w, "cannot submit run", http.StatusInternalServerError)
			return
		}
		slotHandedToRun = true
		writeEndpointResponse(w, http.StatusAccepted, acceptedType, acceptedBody)
	})
}

// syncRunStatusCode maps the final status of a sync run to its HTTP status.
func syncRunStatusCode(status string) int {
	switch status {
	case "success":
		return http.StatusOK
	case "canceled":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// writeSyncRunResponse answers a sync request once its run has finished. Only
// a successful run gets the endpoint's response.body; a failed or canceled run
// gets an empty body, because the nodes the body reads may have no result.
func writeSyncRunResponse(w http.ResponseWriter, ep preparedEndpoint, id, status string, results map[string]nodeResult) {
	if status != "success" {
		writeEndpointResponse(w, syncRunStatusCode(status), "", nil)
		return
	}
	contentType, body, err := endpointResponse(ep, id, results)
	if err != nil {
		slog.Error("cannot render webhook response", "run_id", id, "path", ep.config.Path, "error", err)
		http.Error(w, "cannot render response", http.StatusInternalServerError)
		return
	}
	writeEndpointResponse(w, syncRunStatusCode(status), contentType, body)
}
