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
	ErrorCode string            `json:"errorCode,omitempty"`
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
