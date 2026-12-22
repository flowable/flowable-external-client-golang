package worker

import (
	"strconv"

	"github.com/flowable/flowable-external-client-golang/flowable"
)

// ExternalWorker is the worker handler function used by the Flowable subscriber.
//
// When SubscribeOptions.Concurrency is greater than 1 this function is called
// from several goroutines at the same time, so a handler must be safe for
// concurrent use. This one is: every value it touches is created inside the
// call. If your handler reaches out to shared state, guard it yourself.
//
// Returning an error is not how failures are reported: return HandlerFail (or
// HandlerBPMNError / HandlerCMMNTerminate) instead. If the handler panics, the
// library recovers, fails the job and carries on with the next one, so a single
// bad job cannot bring the worker down.
func ExternalWorker(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
	// Initialize the response object
	res := &flowable.HandlerResult{
		Status:    flowable.HandlerSuccess,
		Variables: []flowable.HandlerVariable{},
		ErrorCode: "",
	}

	// status is the HTTP status of the acquire call that produced this job, so
	// it is normally 2xx. An acquire that fails outright is logged and retried
	// by the subscriber without reaching the handler; this guard only catches
	// the unusual case of a non-success status that still carried a job.
	if status >= 400 {
		res.ErrorCode = strconv.Itoa(status)
		res.Status = flowable.HandlerFail
	}

	if body != "" {
		vars, err := flowable.ExtractVariablesFromBody(body)
		if err != nil {
			res.ErrorCode = err.Error()
			res.Status = flowable.HandlerFail
		} else {
			// Process variables as needed - here we simply add them to the response
			res.Variables = append(res.Variables, vars...)

			// Example: assign the "inputVar" variable (if present) to a Go string named inputVar
			inputVar := flowable.GetVar(vars, "inputVar")
			_ = inputVar

			// Example: Add a dummy variable for testing
			res.Variables = append(res.Variables, flowable.HandlerVariable{Name: "dummy", Type: "string", Value: "a simple string"})

			// Set response code to success
			res.Status = flowable.HandlerSuccess
		}
	}

	return res.Status, res
}
