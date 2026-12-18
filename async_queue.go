package katabira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// errRunTooLargeForQueue is returned by checkSubmittable when the message
// for a run would exceed what its queue accepts. The webhook answers 413.
var errRunTooLargeForQueue = errors.New("request is too large to send through the async queue")

// asyncRunMessage is the message a queue carries for one accepted run, with
// its input, so that any instance of the service can execute it. Cloud Tasks
// sends it as the task body and SQS as the message body. A message whose
// run-format-version differs from this katabira's is refused.
type asyncRunMessage struct {
	RunFormatVersion string `json:"run-format-version"`
	RunID            string `json:"run-id"`
	Endpoint         string `json:"endpoint"`
	InputMediaType   string `json:"input-media-type"`
	Input            []byte `json:"input"`
}

// encodeAsyncRunMessage returns job as a message of at most maxBytes, or an
// error wrapping errRunTooLargeForQueue.
func encodeAsyncRunMessage(job acceptedRun, maxBytes int, queue string) ([]byte, error) {
	if len(job.body) > maxBytes {
		return nil, fmt.Errorf("%w: the request body is %d bytes, over the %d of %s", errRunTooLargeForQueue, len(job.body), maxBytes, queue)
	}
	message, err := json.Marshal(asyncRunMessage{
		RunFormatVersion: runFormatVersion,
		RunID:            job.id,
		Endpoint:         job.endpoint,
		InputMediaType:   job.mediaType,
		Input:            job.body,
	})
	if err != nil {
		return nil, fmt.Errorf("encode message: %w", err)
	}
	if len(message) > maxBytes {
		return nil, fmt.Errorf("%w: the message would be %d bytes, over the %d of %s", errRunTooLargeForQueue, len(message), maxBytes, queue)
	}
	return message, nil
}

// decodeAsyncRunMessage reads one delivered message and checks it like the
// webhook checks a request: the run ID, an async endpoint of this server,
// and the input against that endpoint's input.
func decodeAsyncRunMessage(server *preparedServer, body []byte) (preparedEndpoint, acceptedRun, error) {
	var message asyncRunMessage
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("decode message: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("decode message: data after the message")
	}
	if message.RunFormatVersion != runFormatVersion {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("message run-format-version is %q, want %q", message.RunFormatVersion, runFormatVersion)
	}
	if !runIDPattern.MatchString(message.RunID) {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("message run-id %q is not a run ID", message.RunID)
	}
	ep, ok := server.endpoint(message.Endpoint)
	if !ok || ep.config.Invocation != invocationAsync {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("message endpoint %q is not an async endpoint", message.Endpoint)
	}
	if _, err := checkRunInput(ep, message.InputMediaType, message.Input); err != nil {
		return preparedEndpoint{}, acceptedRun{}, fmt.Errorf("message input for %s: %w", message.Endpoint, err)
	}
	return ep, acceptedRun{id: message.RunID, endpoint: message.Endpoint, mediaType: message.InputMediaType, body: message.Input}, nil
}

// deliveredRuns tracks the runs that execute in this process when async
// runs go through a queue that delivers them back, so that a delivery of a
// run already executing here is not run twice at once.
type deliveredRuns struct {
	mu        sync.Mutex
	executing map[string]bool
}

// startExecuting records that id executes in this process, through a
// delivery or a sync request. It returns false when the run is already
// executing here.
func (d *deliveredRuns) startExecuting(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.executing == nil {
		d.executing = map[string]bool{}
	}
	if d.executing[id] {
		return false
	}
	d.executing[id] = true
	return true
}

func (d *deliveredRuns) finishExecuting(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.executing, id)
}

// recordSubmitFailure marks a run failed after sending its message was
// reported as failed, unless a delivery of the message has already started
// the run here: the message may exist even though sending it returned an
// error.
func (d *deliveredRuns) recordSubmitFailure(store runStore, runDir, id, tag string, submitErr error) {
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
	_ = writeFinalRunStatus(store, runDir, id, "failed", tag, submitErr)
}

// settledRunStatus returns "success" or "failed" when the run executed and
// ended so; a redelivery of it is not run again. With run.store it reads the
// records of every instance from store, otherwise only those of this instance.
// It returns "" for a run that never started (no selection.json), such as
// one whose message could not be sent, and for a canceled run.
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

// deliveryOutcome is how a delivered run ended in this process. Only
// deliveryDone lets the queue forget the message; on any other outcome the
// queue delivers it again, until its retry limit.
type deliveryOutcome int

const (
	// deliveryDone: the run ended success or failed, now or before.
	deliveryDone deliveryOutcome = iota
	// deliveryExecuting: the run is still executing in this process.
	deliveryExecuting
	// deliveryNoSlot: every execution slot is taken.
	deliveryNoSlot
	// deliveryStopping: the server is stopping.
	deliveryStopping
	// deliveryCanceled: the run was canceled by shutdown.
	deliveryCanceled
	// deliveryError: the run's directory could not be read or written.
	deliveryError
)

// executeDelivered executes a run that a queue delivered, sharing the
// execution slots of the webhook. A run already settled in this process is
// not run again.
func (d *deliveredRuns) executeDelivered(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup, ep preparedEndpoint, job acceptedRun) (deliveryOutcome, error) {
	if serverCtx.Err() != nil {
		return deliveryStopping, nil
	}
	if !d.startExecuting(job.id) {
		return deliveryExecuting, nil
	}
	defer d.finishExecuting(job.id)
	runDir := runDirectory(ep.plan.project, job.id)
	store := ep.plan.store
	settled, err := settledRunStatus(serverCtx, store, runDir)
	if err != nil {
		return deliveryError, fmt.Errorf("read delivered run: %w", err)
	}
	if settled != "" {
		slog.Info("queue delivered a settled run", "run_id", job.id, "status", settled)
		return deliveryDone, nil
	}
	if store != nil {
		// A previous delivery may have finished here but failed to publish
		// run.json. Retry only the publication, not the DAG. The selection
		// check excludes failures recorded before any delivery ran.
		localStatus, err := settledRunStatus(serverCtx, nil, runDir)
		if err != nil {
			return deliveryError, fmt.Errorf("read local delivered run: %w", err)
		}
		if localStatus != "" {
			if err := syncRunRecords(serverCtx, store, runDir, "run.json"); err != nil {
				return deliveryError, fmt.Errorf("publish local delivered run result: %w", err)
			}
			return deliveryDone, nil
		}
	}
	slots := server.runSlots()
	select {
	case slots <- struct{}{}:
	default:
		return deliveryNoSlot, nil
	}
	work.Add(1)
	defer work.Done()
	defer func() { <-slots }()
	if err := saveAcceptedRun(serverCtx, store, runDir, job.body, ep.config.Tag); err != nil {
		return deliveryError, fmt.Errorf("save delivered run: %w", err)
	}
	status, _, saveErr := executeAcceptedRun(serverCtx, ep, job)
	if status == "canceled" {
		return deliveryCanceled, nil
	}
	if saveErr != nil {
		return deliveryError, fmt.Errorf("save delivered run result: %w", saveErr)
	}
	return deliveryDone, nil
}

const (
	asyncTypeInMemory   = "in-memory"
	asyncTypeCloudTasks = "cloud-tasks"
	asyncTypeSQS        = "sqs"
)

// asyncQueue is the queue that the profile's async section selects. Both
// fields are nil when async runs execute in memory.
type asyncQueue struct {
	cloudTasks *cloudTasksRunDelivery
	sqs        *sqsRunQueue
}

// prepareAsyncQueue reads the profile's async section. Runs execute in
// memory, the default, when the section is missing. type is read as
// written, like auth.type; every other value is rendered with env().
func prepareAsyncQueue(section *yaml.Node, endpointPaths []string, runTimeout time.Duration) (asyncQueue, error) {
	if section == nil || section.Kind == 0 || section.Tag == "!!null" {
		return asyncQueue{}, nil
	}
	var header struct {
		Type string `yaml:"type"`
	}
	if err := section.Decode(&header); err != nil {
		return asyncQueue{}, fmt.Errorf("async: %w", err)
	}
	settings, err := newRenderedSettings(section)
	if err != nil {
		return asyncQueue{}, fmt.Errorf("async %w", err)
	}
	switch header.Type {
	case asyncTypeInMemory:
		var s struct {
			Type string `yaml:"type"`
		}
		if err := settings.Decode(&s); err != nil {
			return asyncQueue{}, fmt.Errorf("async: %w", err)
		}
		return asyncQueue{}, nil
	case asyncTypeCloudTasks:
		d, err := newCloudTasksRunDelivery(settings, endpointPaths, os.Getenv("K_SERVICE"))
		if err != nil {
			return asyncQueue{}, fmt.Errorf("async type %s: %w", asyncTypeCloudTasks, err)
		}
		if runTimeout == 0 || runTimeout >= cloudTasksDispatchDeadline {
			slog.Warn("runs that reach the Cloud Tasks dispatch deadline are delivered again; set run.timeout below it", "run_timeout", runTimeout.String(), "dispatch_deadline", cloudTasksDispatchDeadline.String())
		}
		return asyncQueue{cloudTasks: d}, nil
	case asyncTypeSQS:
		q, err := newSQSRunQueue(settings)
		if err != nil {
			return asyncQueue{}, fmt.Errorf("async type %s: %w", asyncTypeSQS, err)
		}
		return asyncQueue{sqs: q}, nil
	}
	return asyncQueue{}, fmt.Errorf("async.type must be one of %s, %s, %s", asyncTypeInMemory, asyncTypeCloudTasks, asyncTypeSQS)
}
