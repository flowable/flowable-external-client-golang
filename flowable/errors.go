package flowable

import (
	"fmt"
	"strings"
)

// Operations reported on a WorkerError. The result operations double as the
// path segment used when posting a result to the engine.
const (
	OperationAcquire       = "acquire"
	OperationResult        = "result"
	OperationComplete      = "complete"
	OperationFail          = "fail"
	OperationBPMNError     = "bpmnError"
	OperationCMMNTerminate = "cmmnTerminate"
)

// WorkerError describes something the subscriber could not do: acquire jobs, or
// get the engine to accept a job result. A result the engine did not accept
// matters, because the job stays locked until its lock expires and is then
// handed to another worker, so the work may be done twice.
type WorkerError struct {
	// Operation is one of the Operation* constants above.
	Operation string
	// JobId is empty for acquire failures.
	JobId string
	// WorkerId is the consumer that hit the problem.
	WorkerId string
	// Status is the HTTP status, or 0 if the request never completed.
	Status int
	// Body is a truncated copy of the response body, when there was one.
	Body string
	// Err is the underlying error, if the failure was not an HTTP status.
	Err error

	// Sent reports whether the request reached the point of being sent. When it
	// is false nothing left this client, so the job is untouched and still ours:
	// the result can be reported as a failure rather than left to its lock
	// expiring. Taken from where the failure happened, not guessed from the
	// error.
	Sent bool

	// Unknown is set when a result was sent but the engine's handling of it
	// cannot be determined, so the job may or may not still be locked. Check its
	// state before compensating: treating it as rejected risks acting twice on
	// work that in fact succeeded. It is set when
	//
	//   - the request did not complete, so the result may have been applied with
	//     only the response lost, or
	//   - the engine answered 5xx, which says it failed rather than that it
	//     refused, and it may have failed after applying the result.
	//
	// When it is false the result was definitely not applied: it was either
	// never sent, or the engine answered 4xx, declining the request rather than
	// failing on it. The job then stays locked until LockDuration expires and is
	// handed to another worker, which will run the work a second time.
	Unknown bool
}

func (e *WorkerError) Error() string {
	subject := e.Operation
	if e.JobId != "" {
		subject += " job " + e.JobId
	}
	switch {
	case e.Err != nil && e.Unknown:
		return fmt.Sprintf("%s: %v (outcome unknown, the engine may have applied it)", subject, e.Err)
	case e.Err != nil:
		return fmt.Sprintf("%s: %v", subject, e.Err)
	case e.Body != "" && e.Unknown:
		return fmt.Sprintf("%s: engine returned HTTP %d: %s (outcome unknown, it may have been applied)", subject, e.Status, e.Body)
	case e.Body != "":
		return fmt.Sprintf("%s: engine returned HTTP %d: %s", subject, e.Status, e.Body)
	case e.Unknown:
		return fmt.Sprintf("%s: engine returned HTTP %d (outcome unknown, it may have been applied)", subject, e.Status)
	default:
		return fmt.Sprintf("%s: engine returned HTTP %d", subject, e.Status)
	}
}

func (e *WorkerError) Unwrap() error { return e.Err }

// maxBodySummary caps how much of an error response body is kept, so that a
// large HTML error page does not end up in a log line or a callback.
const maxBodySummary = 512

// summarize trims a response body down to something loggable.
func summarize(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > maxBodySummary {
		return s[:maxBodySummary] + "... (truncated)"
	}
	return s
}
