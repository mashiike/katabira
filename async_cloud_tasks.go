package katabira

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/compute/metadata"
	"google.golang.org/api/cloudtasks/v2"
	"gopkg.in/yaml.v3"
)

const (
	asyncTypeInMemory   = "in-memory"
	asyncTypeCloudTasks = "cloud-tasks"
)

// googleIDTokenIssuer is the issuer of the OIDC tokens Cloud Tasks attaches
// to the requests it delivers.
const googleIDTokenIssuer = "https://accounts.google.com"

// cloudTasksDispatchDeadline is the longest Cloud Tasks lets an HTTP target
// answer a delivery. A run still executing past it is delivered again.
const cloudTasksDispatchDeadline = 30 * time.Minute

// cloudTasksMaxTaskBytes is the largest task Cloud Tasks accepts.
const cloudTasksMaxTaskBytes = 1 << 20

// cloudTasksMaxMessageBytes is the largest task body, cloudTasksRunMessage
// as JSON, that submit sends. The rest of cloudTasksMaxTaskBytes is left for
// the URL, headers, and OIDC settings of the task.
const cloudTasksMaxMessageBytes = cloudTasksMaxTaskBytes - 16<<10

// cloudTasksCreateTimeout bounds one call that adds a task to the queue.
const cloudTasksCreateTimeout = 30 * time.Second

// cloudRunDeliveryPath is where a serve on Cloud Run without async.url
// receives deliveries.
const cloudRunDeliveryPath = "/_katabira/tasks"

var (
	errRunTooLargeForCloudTasks = errors.New("request is too large to send through Cloud Tasks")
	errInvalidDeliveryHost      = errors.New("request Host cannot address Cloud Tasks deliveries")
)

// deliveryHostPattern matches a lower-case DNS name, checked on the host
// built from the metadata server's answers.
var deliveryHostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// maxCloudRunHostLabel is the longest first label of a deterministic Cloud
// Run URL; a service whose name and project number do not fit has none.
const maxCloudRunHostLabel = 63

// runIDPattern matches the run IDs newRunID makes. A delivered run ID becomes
// a directory name, so nothing else is accepted.
var runIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)

type cloudTasksSettings struct {
	Type           string `yaml:"type"`
	Queue          string `yaml:"queue"`
	URL            string `yaml:"url"`
	Audience       string `yaml:"audience"`
	ServiceAccount string `yaml:"service-account"`
}

// cloudTasksTaskCreator adds one task to a Cloud Tasks queue.
type cloudTasksTaskCreator interface {
	createTask(ctx context.Context, queueName string, task *cloudtasks.Task) error
}

type googleCloudTasksCreator struct {
	service *cloudtasks.Service
}

func (g googleCloudTasksCreator) createTask(ctx context.Context, queueName string, task *cloudtasks.Task) error {
	_, err := g.service.Projects.Locations.Queues.Tasks.Create(queueName, &cloudtasks.CreateTaskRequest{Task: task}).Context(ctx).Do()
	return err
}

// deliveryAuthenticator verifies that a delivery carries an ID token issued
// for audience.
type deliveryAuthenticator interface {
	authenticateFor(r *http.Request, audience string) error
	Challenge() string
}

// cloudTasksRunDelivery runs async runs through Cloud Tasks: submit adds a
// task for each accepted run to queueName, and Cloud Tasks POSTs it back to
// this serve at deliveryPath, where serveDelivery executes the run.
// Deliveries must carry a Google ID token issued to serviceAccount. On Cloud
// Run without async.url, url is empty, cloudRunService is the service's name,
// and connect sets cloudRunHost to its deterministic run.app host; each task
// is then sent to the Host of the webhook request that accepted its run when
// it is that host (see deliveryTarget). It is built from the profile's async
// section when serve starts; connect creates the API client before requests
// arrive.
type cloudTasksRunDelivery struct {
	queueName       string
	url             string
	cloudRunService string
	cloudRunHost    string
	deliveryPath    string
	audience        string
	serviceAccount  string
	authenticator   deliveryAuthenticator
	creator         cloudTasksTaskCreator

	mu        sync.Mutex
	executing map[string]bool
}

// cloudTasksRunMessage is the body of a task: one accepted run, with its
// input, so that any instance of the service can execute it. A delivery
// whose run-format-version differs from this katabira's is refused.
type cloudTasksRunMessage struct {
	RunFormatVersion string `json:"run-format-version"`
	RunID            string `json:"run-id"`
	Endpoint         string `json:"endpoint"`
	InputMediaType   string `json:"input-media-type"`
	Input            []byte `json:"input"`
}

// prepareCloudTasksRunDelivery reads the profile's async section. It returns
// nil when async runs execute in memory, the default when the section is
// missing. type is read as written, like auth.type; every other value is
// rendered with env().
func prepareCloudTasksRunDelivery(section *yaml.Node, endpointPaths []string, runTimeout time.Duration) (*cloudTasksRunDelivery, error) {
	if section == nil || section.Kind == 0 || section.Tag == "!!null" {
		return nil, nil
	}
	var header struct {
		Type string `yaml:"type"`
	}
	if err := section.Decode(&header); err != nil {
		return nil, fmt.Errorf("async: %w", err)
	}
	settings, err := newRenderedSettings(section)
	if err != nil {
		return nil, fmt.Errorf("async %w", err)
	}
	switch header.Type {
	case asyncTypeInMemory:
		var s struct {
			Type string `yaml:"type"`
		}
		if err := settings.Decode(&s); err != nil {
			return nil, fmt.Errorf("async: %w", err)
		}
		return nil, nil
	case asyncTypeCloudTasks:
		d, err := newCloudTasksRunDelivery(settings, endpointPaths, os.Getenv("K_SERVICE"))
		if err != nil {
			return nil, fmt.Errorf("async type %s: %w", asyncTypeCloudTasks, err)
		}
		if runTimeout == 0 || runTimeout >= cloudTasksDispatchDeadline {
			slog.Warn("runs that reach the Cloud Tasks dispatch deadline are delivered again; set run.timeout below it", "run_timeout", runTimeout.String(), "dispatch_deadline", cloudTasksDispatchDeadline.String())
		}
		return d, nil
	}
	return nil, fmt.Errorf("async.type must be one of %s, %s", asyncTypeInMemory, asyncTypeCloudTasks)
}

// newCloudTasksRunDelivery builds the delivery from the rendered settings.
// url may be omitted only on Cloud Run, where cloudRunService is the
// service's name (K_SERVICE), and a delivery URL is then made only from a
// Host that is the service's deterministic run.app host: Cloud Run routes it
// by Host and does not deliver a request for another host, while a load
// balancer or another platform setting K_SERVICE may pass any Host,
// including the host of a service with the same name in another project. A
// client-supplied X-Forwarded-Host reaches the container unchanged, so it is
// never read.
func newCloudTasksRunDelivery(settings renderedSettings, endpointPaths []string, cloudRunService string) (*cloudTasksRunDelivery, error) {
	var s cloudTasksSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if !validCloudTasksQueueName(s.Queue) {
		return nil, fmt.Errorf("queue must be a queue name (projects/PROJECT/locations/LOCATION/queues/QUEUE), got %q", s.Queue)
	}
	deliveryPath := cloudRunDeliveryPath
	if s.URL == "" && cloudRunService == "" {
		return nil, fmt.Errorf("url is required unless serve runs on Cloud Run (K_SERVICE is set)")
	}
	if s.URL != "" {
		target, err := url.Parse(s.URL)
		if err != nil {
			return nil, fmt.Errorf("url: %w", err)
		}
		if target.Scheme != "https" || target.Host == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
			return nil, fmt.Errorf("url must be an https URL without user info, query, or fragment, got %q", s.URL)
		}
		deliveryPath = target.Path
		if deliveryPath == "" {
			deliveryPath = "/"
		}
	}
	for _, path := range endpointPaths {
		if path == deliveryPath {
			if s.URL == "" {
				return nil, fmt.Errorf("delivery path %s, used when url is omitted, is also an endpoint path; set url", deliveryPath)
			}
			return nil, fmt.Errorf("url path %s is also an endpoint path", deliveryPath)
		}
	}
	if s.ServiceAccount == "" {
		return nil, fmt.Errorf("service-account is required")
	}
	audience := s.Audience
	if audience == "" {
		audience = s.URL
	}
	return &cloudTasksRunDelivery{
		queueName: s.Queue,
		url:       s.URL,
		cloudRunService: func() string {
			if s.URL == "" {
				return cloudRunService
			}
			return ""
		}(),
		deliveryPath:   deliveryPath,
		audience:       audience,
		serviceAccount: s.ServiceAccount,
		authenticator:  &oidcAuth{issuer: googleIDTokenIssuer, audience: audience, claims: map[string]string{"email": s.ServiceAccount}},
		executing:      map[string]bool{},
	}, nil
}

func validCloudTasksQueueName(name string) bool {
	parts := strings.Split(name, "/")
	return len(parts) == 6 && parts[0] == "projects" && parts[1] != "" && parts[2] == "locations" && parts[3] != "" && parts[4] == "queues" && parts[5] != ""
}

// connect creates the Cloud Tasks API client with ADC and, without url,
// reads the service's run.app host from the metadata server.
func (d *cloudTasksRunDelivery) connect(ctx context.Context) error {
	service, err := cloudtasks.NewService(ctx)
	if err != nil {
		return fmt.Errorf("create Cloud Tasks client: %w", err)
	}
	d.creator = googleCloudTasksCreator{service: service}
	if d.cloudRunService != "" {
		host, err := resolveCloudRunHost(ctx, d.cloudRunService, metadata.GetWithContext)
		if err != nil {
			return fmt.Errorf("async url is omitted: %w", err)
		}
		d.cloudRunHost = host
	}
	return nil
}

// resolveCloudRunHost returns SERVICE-PROJECT_NUMBER.REGION.run.app, the
// deterministic host of the Cloud Run service, from the metadata server
// through get. Only this host is used because it pins the project: a hash
// URL or a host of the same service name does not.
func resolveCloudRunHost(ctx context.Context, service string, get func(ctx context.Context, suffix string) (string, error)) (string, error) {
	projectNumber, err := get(ctx, "project/numeric-project-id")
	if err != nil {
		return "", fmt.Errorf("read the project number from the metadata server: %w", err)
	}
	region, err := get(ctx, "instance/region")
	if err != nil {
		return "", fmt.Errorf("read the region from the metadata server: %w", err)
	}
	region = region[strings.LastIndex(region, "/")+1:]
	label := service + "-" + strings.TrimSpace(projectNumber)
	if len(label) > maxCloudRunHostLabel {
		return "", fmt.Errorf("service %s has no deterministic run.app URL (%s is over %d characters); set url", service, label, maxCloudRunHostLabel)
	}
	host := strings.ToLower(label + "." + region + ".run.app")
	if !deliveryHostPattern.MatchString(host) {
		return "", fmt.Errorf("metadata server gave %q, which does not make a host", host)
	}
	return host, nil
}

// deliveryTarget returns the URL a task is delivered to and the audience of
// its ID token. Without a configured url the URL, and the audience unless
// one is configured, are made from host, the Host of the webhook request on
// submit and of the delivery itself on delivery, so they agree because Cloud
// Tasks POSTs to that URL. host must then be the service's deterministic run.app
// host, set by connect.
func (d *cloudTasksRunDelivery) deliveryTarget(host string) (target, audience string, err error) {
	target, audience = d.url, d.audience
	if target == "" {
		host = strings.ToLower(host)
		if d.cloudRunHost == "" || host != d.cloudRunHost {
			return "", "", fmt.Errorf("%w: %q", errInvalidDeliveryHost, host)
		}
		target = "https://" + host + d.deliveryPath
	}
	if audience == "" {
		audience = target
	}
	return target, audience, nil
}

// executesOnSubmit is false: a run sent to Cloud Tasks executes when it is
// delivered, and the delivery takes the execution slot.
func (d *cloudTasksRunDelivery) executesOnSubmit() bool { return false }

// checkSubmittable returns an error wrapping errRunTooLargeForCloudTasks when
// the task for job would exceed the Cloud Tasks size limit, and one wrapping
// errInvalidDeliveryHost when no delivery URL can be made from its Host.
func (d *cloudTasksRunDelivery) checkSubmittable(job acceptedRun) error {
	if _, _, err := d.deliveryTarget(job.requestHost); err != nil {
		return err
	}
	_, err := encodeCloudTasksRunMessage(job)
	return err
}

func encodeCloudTasksRunMessage(job acceptedRun) ([]byte, error) {
	if len(job.body) > cloudTasksMaxMessageBytes {
		return nil, fmt.Errorf("%w: the request body is %d bytes, over %d", errRunTooLargeForCloudTasks, len(job.body), cloudTasksMaxMessageBytes)
	}
	message, err := json.Marshal(cloudTasksRunMessage{
		RunFormatVersion: runFormatVersion,
		RunID:            job.id,
		Endpoint:         job.endpoint,
		InputMediaType:   job.mediaType,
		Input:            job.body,
	})
	if err != nil {
		return nil, fmt.Errorf("encode task: %w", err)
	}
	if len(message) > cloudTasksMaxMessageBytes {
		return nil, fmt.Errorf("%w: the task body would be %d bytes, over %d", errRunTooLargeForCloudTasks, len(message), cloudTasksMaxMessageBytes)
	}
	return message, nil
}

// submit adds one task for job. Adding it ignores the cancellation of ctx,
// so a webhook client that disconnects cannot leave a task created for a run
// the webhook reported as failed, and is bounded by cloudTasksCreateTimeout.
func (d *cloudTasksRunDelivery) submit(ctx context.Context, job acceptedRun, release func()) error {
	release()
	target, audience, err := d.deliveryTarget(job.requestHost)
	if err != nil {
		return err
	}
	message, err := encodeCloudTasksRunMessage(job)
	if err != nil {
		return err
	}
	task := &cloudtasks.Task{
		DispatchDeadline: strconv.Itoa(int(cloudTasksDispatchDeadline.Seconds())) + "s",
		HttpRequest: &cloudtasks.HttpRequest{
			HttpMethod: http.MethodPost,
			Url:        target,
			Headers:    map[string]string{"Content-Type": "application/json"},
			Body:       base64.StdEncoding.EncodeToString(message),
			OidcToken:  &cloudtasks.OidcToken{ServiceAccountEmail: d.serviceAccount, Audience: audience},
		},
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cloudTasksCreateTimeout)
	defer cancel()
	if err := d.creator.createTask(ctx, d.queueName, task); err != nil {
		return fmt.Errorf("create Cloud Tasks task: %w", err)
	}
	return nil
}

// startExecuting records that id executes in this process, through a
// delivery or a sync request. It returns false when the run is already
// executing here.
func (d *cloudTasksRunDelivery) startExecuting(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.executing[id] {
		return false
	}
	d.executing[id] = true
	return true
}

func (d *cloudTasksRunDelivery) finishExecuting(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.executing, id)
}

// recordSubmitFailure marks a run failed after its task creation was
// reported as failed, unless a delivery of the task has already started the
// run here: the task may exist even though creating it returned an error.
func (d *cloudTasksRunDelivery) recordSubmitFailure(store runStore, runDir, id, tag string, submitErr error) {
	if !d.startExecuting(id) {
		return
	}
	defer d.finishExecuting(id)
	_, err := readRunRecord(context.Background(), store, runDir, "selection.json")
	if err == nil {
		return
	}
	if !errors.Is(err, os.ErrNotExist) {
		slog.Error("cannot check whether a run started; leaving its status", "run_id", id, "error", err)
		return
	}
	writeFinalRunStatus(store, runDir, id, "failed", tag, submitErr)
}

// decodeDelivery reads one delivered task and checks it like the webhook
// checks a request: the run ID, an async endpoint of this server, and the
// input against that endpoint's input.
func (d *cloudTasksRunDelivery) decodeDelivery(server *preparedServer, body []byte) (preparedEndpoint, acceptedRun, error) {
	var message cloudTasksRunMessage
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("decode task: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("decode task: data after the message")
	}
	if message.RunFormatVersion != runFormatVersion {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("task run-format-version is %q, want %q", message.RunFormatVersion, runFormatVersion)
	}
	if !runIDPattern.MatchString(message.RunID) {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("task run-id %q is not a run ID", message.RunID)
	}
	ep, ok := server.endpoint(message.Endpoint)
	if !ok || ep.config.Invocation != invocationAsync {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("task endpoint %q is not an async endpoint", message.Endpoint)
	}
	if _, err := checkRunInput(ep, message.InputMediaType, message.Input); err != nil {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("task input for %s: %w", message.Endpoint, err)
	}
	return ep, acceptedRun{id: message.RunID, endpoint: message.Endpoint, mediaType: message.InputMediaType, body: message.Input}, nil
}

// settledRunStatus returns "success" or "failed" when the run executed and
// ended so; a redelivery of it is not run again. With run.store it reads the
// records of every instance from store, otherwise only those of this instance.
// It returns "" for a run that never started (no selection.json), such as
// one whose task creation was reported as failed, and for a canceled run.
func settledRunStatus(ctx context.Context, store runStore, runDir string) (string, error) {
	if _, err := readRunRecord(ctx, store, runDir, "selection.json"); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	data, err := readRunRecord(ctx, store, runDir, "run.json")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var record struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return "", fmt.Errorf("read run.json: %w", err)
	}
	if record.Status == "success" || record.Status == "failed" {
		return record.Status, nil
	}
	return "", nil
}

// serveDelivery executes a run that Cloud Tasks delivered and answers when
// it ends. 200 tells Cloud Tasks the run reached success or failed, so a
// failed workflow is not retried. Cloud Tasks delivers the task again after
// any other status: the run is already executing here (409), every execution
// slot is taken (429), the server is stopping or the run was canceled (503),
// and also a delivery that can never run (400, 401), until the queue's retry
// limit. A run already settled on this instance is answered 200 without
// running.
func (d *cloudTasksRunDelivery) serveDelivery(serverCtx context.Context, w http.ResponseWriter, r *http.Request, server *preparedServer, work *sync.WaitGroup, slots chan struct{}) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_, audience, err := d.deliveryTarget(r.Host)
	if err != nil {
		slog.Warn("cloud tasks delivery rejected", "path", d.deliveryPath, "error", err)
		http.Error(w, "invalid host", http.StatusBadRequest)
		return
	}
	if err := d.authenticator.authenticateFor(r, audience); err != nil {
		slog.Warn("cloud tasks delivery authentication failed", "path", d.deliveryPath, "error", err)
		if errors.Is(err, errAuthUnavailable) {
			w.Header().Set("Retry-After", strconv.Itoa(int(oidcDiscoveryRetry.Seconds())))
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("WWW-Authenticate", d.authenticator.Challenge())
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, cloudTasksMaxTaskBytes))
	if err != nil {
		slog.Error("cannot read cloud tasks delivery", "error", err)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "task too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid task body", http.StatusBadRequest)
		return
	}
	ep, job, err := d.decodeDelivery(server, body)
	if err != nil {
		slog.Error("cannot accept cloud tasks delivery", "error", err)
		http.Error(w, "invalid task", http.StatusBadRequest)
		return
	}
	if serverCtx.Err() != nil {
		http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
		return
	}
	if !d.startExecuting(job.id) {
		slog.Warn("cloud tasks delivered a run that is still executing", "run_id", job.id)
		http.Error(w, "run is executing", http.StatusConflict)
		return
	}
	defer d.finishExecuting(job.id)
	runDir := runDirectory(ep.plan.project, job.id)
	settled, err := settledRunStatus(r.Context(), ep.plan.store, runDir)
	if err != nil {
		slog.Error("cannot read delivered run", "run_id", job.id, "error", err)
		http.Error(w, "cannot read run", http.StatusInternalServerError)
		return
	}
	if settled != "" {
		slog.Info("cloud tasks delivered a settled run", "run_id", job.id, "status", settled)
		w.WriteHeader(http.StatusOK)
		return
	}
	select {
	case slots <- struct{}{}:
	default:
		slog.Warn("cloud tasks delivery deferred: too many concurrent runs", "run_id", job.id, "max_concurrent_runs", server.maxConcurrentRuns)
		http.Error(w, "too many concurrent runs", http.StatusTooManyRequests)
		return
	}
	work.Add(1)
	status, err := func() (string, error) {
		defer work.Done()
		defer func() { <-slots }()
		if err := saveAcceptedRun(serverCtx, ep.plan.store, runDir, job.body, ep.config.Tag); err != nil {
			return "", err
		}
		status, _ := executeAcceptedRun(serverCtx, ep, job)
		return status, nil
	}()
	switch {
	case err != nil:
		slog.Error("cannot save delivered run", "run_id", job.id, "error", err)
		http.Error(w, "cannot save run", http.StatusInternalServerError)
	case status == "canceled":
		http.Error(w, "run canceled", http.StatusServiceUnavailable)
	default:
		w.WriteHeader(http.StatusOK)
	}
}
