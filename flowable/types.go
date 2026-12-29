package flowable

import (
	"time"
)

// HandlerStatus indicates how the handler processed a job.
type HandlerStatus string

const (
	HandlerSuccess       HandlerStatus = "success"
	HandlerFail          HandlerStatus = "fail"
	HandlerBPMNError     HandlerStatus = "bpmnError"
	HandlerCMMNTerminate HandlerStatus = "cmmnTerminate"
)

// HandlerVariable represents a single variable in the handler result.
type HandlerVariable struct {
	Name  string      `json:"name"`
	Type  string      `json:"type"`
	Value interface{} `json:"value"`
}

// HandlerResult is the structured response returned by the handler.
type HandlerResult struct {
	Status HandlerStatus `json:"status"`
	// WorkerId is set by the library to the id that locked the job. Any value
	// set by a handler is ignored, because it has to match the lock owner.
	WorkerId  string            `json:"workerId,omitempty"`
	Variables []HandlerVariable `json:"variables"`
	// ErrorCode names the BPMN error to throw, for HandlerBPMNError.
	ErrorCode string `json:"errorCode,omitempty"`

	// The rest apply to HandlerFail. Without them a deliberate failure reaches
	// Flowable with no reason attached: the engine ignores ErrorCode on a
	// failure, so whoever looks at the job later sees nothing.
	//
	// ErrorMessage becomes the job's exception message.
	ErrorMessage string `json:"errorMessage,omitempty"`
	// ErrorDetails carries the longer explanation, such as a stack trace.
	ErrorDetails string `json:"errorDetails,omitempty"`
	// Retries sets how many attempts the job has left, rather than letting the
	// engine take one away. Zero means give up now; leave it nil for the
	// default behaviour.
	Retries *int `json:"retries,omitempty"`
	// RetryTimeout is how long to wait before the job may be tried again, as an
	// ISO-8601 duration such as "PT5M".
	RetryTimeout string `json:"retryTimeout,omitempty"`
}

// Callback function type. The handler returns a HandlerStatus and an optional structured result.
type ResponseHandler func(status int, body string) (HandlerStatus, *HandlerResult)

// AcquireRequest represents the body sent to the acquire endpoint.
type AcquireRequest struct {
	Topic           string `json:"topic"`
	LockDuration    string `json:"lockDuration"`
	NumberOfTasks   int    `json:"numberOfTasks"`
	NumberOfRetries int    `json:"numberOfRetries"`
	WorkerId        string `json:"workerId"`
	ScopeType       string `json:"scopeType"`
	// Connection and runtime settings (not sent in JSON body)
	URL      string        `json:"-"`
	Interval time.Duration `json:"-"`
}
