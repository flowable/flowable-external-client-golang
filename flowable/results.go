package flowable

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
)

// handle_worker_response posts the handler's result to the engine and returns
// an error if the engine did not accept it.
func handle_worker_response(baseURL string, workerId string, jobId string, resStatus HandlerStatus, resObj *HandlerResult) error {
	// The worker id sent back must match the one that locked the job, which only
	// the consumer knows, so the library always owns it and any value set by the
	// handler is ignored. Work on a copy: the handler may reuse or share the
	// result it returned, and mutating it would be a data race between consumers.
	if resObj == nil {
		resObj = &HandlerResult{}
	} else {
		res := *resObj
		resObj = &res
	}
	resObj.WorkerId = workerId

	var operation string
	switch resStatus {
	case HandlerSuccess:
		operation = OperationComplete
	case HandlerFail:
		operation = OperationFail
		if resObj.ErrorCode == "" {
			resObj.ErrorCode = "failed"
		}
	case HandlerBPMNError:
		operation = OperationBPMNError
		if resObj.ErrorCode == "" {
			resObj.ErrorCode = "bpmnError"
		}
	case HandlerCMMNTerminate:
		operation = OperationCMMNTerminate
		if resObj.ErrorCode == "" {
			resObj.ErrorCode = "cmmnTerminate"
		}
	default:
		return &WorkerError{
			Operation: OperationResult,
			JobId:     jobId,
			Err:       fmt.Errorf("unhandled handler status %q", resStatus),
		}
	}

	return postResult(baseURL, operation, jobId, resObj)
}

// postResult posts a single job result to the engine. A transport failure or a
// non-2xx response is returned as an error: the engine has not accepted the
// result, so the job stays locked until its lock expires and is then handed to
// another worker.
func postResult(baseURL string, operation string, jobId string, res *HandlerResult) error {
	if jobId == "" {
		return &WorkerError{
			Operation: operation,
			Err:       errors.New("the acquired job carried no job id"),
		}
	}

	payload, err := json.Marshal(res)
	if err != nil {
		return &WorkerError{
			Operation: operation,
			JobId:     jobId,
			Err:       fmt.Errorf("could not encode result: %w", err),
		}
	}

	path := baseURL + job_api + "/acquire/jobs/" + jobId + "/" + operation
	status, body, err := restPost(path, payload)
	if err != nil {
		// The request did not complete, so whether the engine applied the result
		// is unknown: it may have been received with only the response lost.
		return &WorkerError{Operation: operation, JobId: jobId, Err: err, Sent: true, Unknown: true}
	}
	// Exactly 204, as the Java and Python clients require: anything else is not
	// what this endpoint returns, and treating it as success would hide it.
	if status != 204 {
		// A 5xx says the engine failed, not that it refused: it may have applied
		// the result and then failed on the way back, so the outcome is unknown.
		// A 4xx is the engine declining the request before acting on it.
		return &WorkerError{
			Operation: operation,
			JobId:     jobId,
			Status:    status,
			Body:      summarize(body),
			Sent:      true,
			Unknown:   status >= 500,
		}
	}

	if loggingEnabled() {
		log.Printf("%s: job %s accepted (status=%d)", operation, jobId, status)
	}
	return nil
}

// shouldFailJob reports whether a failed result post is worth reporting to the
// engine as a failure of the job.
//
// Only when the result definitely was not applied and the job is still ours: a
// 400, where the engine read the result and refused its content, or a failure
// before anything was sent. Both repeat identically on every redelivery, so
// without this the lock simply expires, the same job comes back, and that
// continues for ever without a retry ever being used.
//
// Not for a 401, 403, 404 or 409, where failing the job would be refused for the
// same reason, and not for a 5xx or a request that did not complete, where the
// engine may have applied the result already.
func shouldFailJob(err error) bool {
	var workerErr *WorkerError
	if !errors.As(err, &workerErr) {
		return false
	}
	return workerErr.Status == 400 || !workerErr.Sent
}
