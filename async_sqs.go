package katabira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-lambda-go/lambdacontext"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/fujiwara/ridge"
)

// sqsSendTimeout bounds one call that sends a run to the queue.
const sqsSendTimeout = 30 * time.Second

// sqsReceiveWaitSeconds is how long one receive call of the local worker
// waits for a message (long polling).
const sqsReceiveWaitSeconds = 20

// sqsMaxReceiveMessages is the most messages one receive call returns.
const sqsMaxReceiveMessages = 10

// sqsRetryVisibility is how soon a message is delivered again when the local
// worker could not start its run, such as when every slot is taken.
const sqsRetryVisibility = 10 * time.Second

// sqsReceiveErrorBackoff is how long the local worker waits after a failed
// receive call before the next one.
const sqsReceiveErrorBackoff = 5 * time.Second

// sqsDefaultMaxMessageBytes is the SQS message size limit used until connect
// reads the queue's own MaximumMessageSize.
const sqsDefaultMaxMessageBytes = 256 << 10

// sqsClient is the part of the SQS API katabira uses.
type sqsClient interface {
	SendMessage(ctx context.Context, params *sqs.SendMessageInput, optFns ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
	ReceiveMessage(ctx context.Context, params *sqs.ReceiveMessageInput, optFns ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, params *sqs.DeleteMessageInput, optFns ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
	ChangeMessageVisibility(ctx context.Context, params *sqs.ChangeMessageVisibilityInput, optFns ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error)
	GetQueueAttributes(ctx context.Context, params *sqs.GetQueueAttributesInput, optFns ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error)
}

type sqsSettings struct {
	Type     string `yaml:"type"`
	QueueURL string `yaml:"queue-url"`
}

// sqsRunQueue runs async runs through an Amazon SQS queue: submit sends a
// message for each accepted run, and serve receives it back and executes
// the run. On Lambda the queue is an event source of the same function and
// handleEvent receives its batches; elsewhere poll receives messages itself.
// It is built from the profile's async section when serve starts; connect
// creates the API client before requests arrive.
type sqsRunQueue struct {
	queueURL        string
	client          sqsClient
	maxMessageBytes int
	// visibilityTimeout is the queue's visibility timeout. The local worker
	// extends a running message's visibility by it before it lapses.
	visibilityTimeout time.Duration

	deliveredRuns
}

func newSQSRunQueue(settings renderedSettings) (*sqsRunQueue, error) {
	var s sqsSettings
	if err := settings.Decode(&s); err != nil {
		return nil, err
	}
	if s.QueueURL == "" {
		return nil, errors.New("queue-url is required")
	}
	u, err := url.Parse(s.QueueURL)
	if err != nil {
		return nil, fmt.Errorf("queue-url: %w", err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" || u.Path == "/" {
		return nil, fmt.Errorf("queue-url must be a queue URL such as https://sqs.REGION.amazonaws.com/ACCOUNT/QUEUE, got %q", s.QueueURL)
	}
	return &sqsRunQueue{queueURL: s.QueueURL, maxMessageBytes: sqsDefaultMaxMessageBytes}, nil
}

// connect creates the SQS client with the default AWS configuration, which
// honors AWS_ENDPOINT_URL and AWS_ENDPOINT_URL_SQS for local emulators, and
// reads the queue's message size limit and visibility timeout.
func (q *sqsRunQueue) connect(ctx context.Context) error {
	if q.client == nil {
		cfg, err := config.LoadDefaultConfig(ctx)
		if err != nil {
			return fmt.Errorf("load AWS configuration for SQS: %w", err)
		}
		q.client = sqs.NewFromConfig(cfg)
	}
	out, err := q.client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl:       aws.String(q.queueURL),
		AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameMaximumMessageSize, types.QueueAttributeNameVisibilityTimeout},
	})
	if err != nil {
		return fmt.Errorf("read attributes of SQS queue %s: %w", q.queueURL, err)
	}
	if v, ok := out.Attributes[string(types.QueueAttributeNameMaximumMessageSize)]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return fmt.Errorf("SQS queue %s has MaximumMessageSize %q", q.queueURL, v)
		}
		q.maxMessageBytes = n
	}
	if v, ok := out.Attributes[string(types.QueueAttributeNameVisibilityTimeout)]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Errorf("SQS queue %s has VisibilityTimeout %q", q.queueURL, v)
		}
		q.visibilityTimeout = time.Duration(n) * time.Second
	}
	return nil
}

// executesOnSubmit is false: a run sent to SQS executes when it is
// received, and the receiver takes the execution slot.
func (q *sqsRunQueue) executesOnSubmit() bool { return false }

// checkSubmittable returns an error wrapping errRunTooLargeForQueue when the
// message for job would exceed the queue's MaximumMessageSize.
func (q *sqsRunQueue) checkSubmittable(job acceptedRun) error {
	_, err := encodeAsyncRunMessage(job, q.maxMessageBytes, "the SQS queue")
	return err
}

// submit sends one message for job. Sending ignores the cancellation of ctx,
// so a webhook client that disconnects cannot leave a message sent for a run
// the webhook reported as failed, and is bounded by sqsSendTimeout.
func (q *sqsRunQueue) submit(ctx context.Context, job acceptedRun, release func()) error {
	release()
	message, err := encodeAsyncRunMessage(job, q.maxMessageBytes, "the SQS queue")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sqsSendTimeout)
	defer cancel()
	if _, err := q.client.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl:    aws.String(q.queueURL),
		MessageBody: aws.String(string(message)),
	}); err != nil {
		return fmt.Errorf("send SQS message: %w", err)
	}
	return nil
}

// receive executes the run in one received message and reports whether the
// queue may delete it. A message that can never run is kept, so that the
// queue's redrive policy moves it to a dead-letter queue.
func (q *sqsRunQueue) receive(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup, messageID, body string) bool {
	ep, job, err := decodeAsyncRunMessage(server, []byte(body))
	if err != nil {
		slog.Error("cannot accept SQS message", "message_id", messageID, "error", err)
		return false
	}
	outcome, err := q.executeDelivered(serverCtx, server, work, ep, job)
	switch outcome {
	case deliveryDone:
		return true
	case deliveryExecuting:
		slog.Warn("SQS delivered a run that is still executing", "run_id", job.id, "message_id", messageID)
	case deliveryNoSlot:
		slog.Warn("SQS message deferred: too many concurrent runs", "run_id", job.id, "message_id", messageID, "max_concurrent_runs", server.maxConcurrentRuns)
	case deliveryStopping, deliveryCanceled:
		slog.Warn("SQS message left for redelivery: server is stopping", "run_id", job.id, "message_id", messageID)
	default:
		slog.Error("cannot execute SQS message", "run_id", job.id, "message_id", messageID, "error", err)
	}
	return false
}

// handleEvent executes the runs of one batch that Lambda's SQS event source
// mapping delivered, concurrently, and reports the messages that must be
// delivered again. The mapping must enable ReportBatchItemFailures;
// otherwise Lambda deletes every message of a batch whose invocation
// succeeds.
func (q *sqsRunQueue) handleEvent(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup, event events.SQSEvent) events.SQSEventResponse {
	failed := make([]bool, len(event.Records))
	var wg sync.WaitGroup
	for i, record := range event.Records {
		wg.Add(1)
		go func() {
			defer wg.Done()
			failed[i] = !q.receive(serverCtx, server, work, record.MessageId, record.Body)
		}()
	}
	wg.Wait()
	response := events.SQSEventResponse{BatchItemFailures: []events.SQSBatchItemFailure{}}
	for i, record := range event.Records {
		if failed[i] {
			response.BatchItemFailures = append(response.BatchItemFailures, events.SQSBatchItemFailure{ItemIdentifier: record.MessageId})
		}
	}
	return response
}

// poll receives messages until serverCtx is canceled, while execution slots
// are free, and executes each in its own goroutine. It is the worker outside
// Lambda.
func (q *sqsRunQueue) poll(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup) {
	slots := server.runSlots()
	// inFlight counts the received messages whose runs have not finished,
	// including those that have not taken their slot yet, so that the next
	// receive does not take more messages than there are slots.
	var inFlight atomic.Int64
	for serverCtx.Err() == nil {
		free := min(cap(slots)-len(slots), cap(slots)-int(inFlight.Load()), sqsMaxReceiveMessages)
		if free <= 0 {
			sleepContext(serverCtx, time.Second)
			continue
		}
		out, err := q.client.ReceiveMessage(serverCtx, &sqs.ReceiveMessageInput{
			QueueUrl:            aws.String(q.queueURL),
			MaxNumberOfMessages: int32(free),
			WaitTimeSeconds:     sqsReceiveWaitSeconds,
		})
		if err != nil {
			if serverCtx.Err() != nil {
				return
			}
			slog.Error("cannot receive SQS messages", "queue_url", q.queueURL, "error", err)
			sleepContext(serverCtx, sqsReceiveErrorBackoff)
			continue
		}
		for _, message := range out.Messages {
			work.Add(1)
			inFlight.Add(1)
			go func() {
				defer work.Done()
				defer inFlight.Add(-1)
				q.receivePolled(serverCtx, server, work, message)
			}()
		}
	}
}

// receivePolled executes one message the local worker received. While the
// run executes, it keeps the message invisible to other receivers; when the
// run ends it deletes the message, or makes it visible again soon when the
// run could not start.
func (q *sqsRunQueue) receivePolled(serverCtx context.Context, server *preparedServer, work *sync.WaitGroup, message types.Message) {
	messageID, receipt := aws.ToString(message.MessageId), message.ReceiptHandle
	stop := make(chan struct{})
	var heartbeat sync.WaitGroup
	if q.visibilityTimeout >= 2*time.Second {
		heartbeat.Add(1)
		go func() {
			defer heartbeat.Done()
			q.keepInvisible(serverCtx, messageID, receipt, stop)
		}()
	}
	done := q.receive(serverCtx, server, work, messageID, aws.ToString(message.Body))
	close(stop)
	heartbeat.Wait()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(serverCtx), sqsSendTimeout)
	defer cancel()
	if done {
		if _, err := q.client.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: aws.String(q.queueURL), ReceiptHandle: receipt}); err != nil {
			slog.Error("cannot delete SQS message; it will be delivered again", "message_id", messageID, "error", err)
		}
		return
	}
	if serverCtx.Err() != nil {
		return
	}
	if _, err := q.client.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl:          aws.String(q.queueURL),
		ReceiptHandle:     receipt,
		VisibilityTimeout: int32(sqsRetryVisibility.Seconds()),
	}); err != nil {
		slog.Warn("cannot shorten the visibility of SQS message", "message_id", messageID, "error", err)
	}
}

// keepInvisible extends the visibility of a message by the queue's
// visibility timeout at half of it, until stop is closed.
func (q *sqsRunQueue) keepInvisible(serverCtx context.Context, messageID string, receipt *string, stop <-chan struct{}) {
	ticker := time.NewTicker(q.visibilityTimeout / 2)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(serverCtx), sqsSendTimeout)
		_, err := q.client.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
			QueueUrl:          aws.String(q.queueURL),
			ReceiptHandle:     receipt,
			VisibilityTimeout: int32(q.visibilityTimeout.Seconds()),
		})
		cancel()
		if err != nil {
			slog.Warn("cannot extend the visibility of SQS message; it may be delivered again while running", "message_id", messageID, "error", err)
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// sqsEventRecords returns the SQS event in payload, or false when payload is
// another kind of Lambda event, such as an HTTP request for Ridge.
func sqsEventRecords(payload json.RawMessage) (events.SQSEvent, bool) {
	var event events.SQSEvent
	if err := json.Unmarshal(payload, &event); err != nil || len(event.Records) == 0 {
		return events.SQSEvent{}, false
	}
	for _, record := range event.Records {
		if record.EventSource != "aws:sqs" {
			return events.SQSEvent{}, false
		}
	}
	return event, true
}

// runLambdaWithSQS serves the Lambda function both as the HTTP handler that
// Ridge would run and as the target of the SQS event source mapping: an
// invocation with SQS records executes their runs, and any other invocation
// is an HTTP event for handler. Ridge's streaming responses are not
// supported here.
func runLambdaWithSQS(ctx context.Context, server *preparedServer, work *sync.WaitGroup, handler http.Handler) error {
	if v, err := strconv.ParseBool(os.Getenv(ridge.StreamingResponseEnv)); err == nil && v {
		return fmt.Errorf("async type %s does not support %s", asyncTypeSQS, ridge.StreamingResponseEnv)
	}
	mux := http.NewServeMux()
	mux.Handle("/", handler)
	lambda.StartWithOptions(func(invocationCtx context.Context, payload json.RawMessage) (any, error) {
		if event, ok := sqsEventRecords(payload); ok {
			return server.sqs.handleEvent(ctx, server, work, event), nil
		}
		req, err := ridge.NewRequest(payload)
		if err != nil {
			slog.Error("cannot read Lambda event", "error", err)
			return nil, err
		}
		if lc, ok := lambdacontext.FromContext(invocationCtx); ok {
			req.Header.Set("Lambda-Runtime-Aws-Request-Id", lc.AwsRequestID)
			req.Header.Set("Lambda-Runtime-Invoked-Function-Arn", lc.InvokedFunctionArn)
		}
		w := ridge.NewResponseWriter()
		mux.ServeHTTP(w, req.WithContext(invocationCtx))
		return w.ResponseFor(req.Header.Get(ridge.PayloadVersionHeaderName)), nil
	}, lambda.WithContext(ctx))
	return nil
}
