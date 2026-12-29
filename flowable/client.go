package flowable

import (
	"encoding/json"
	"fmt"
)

const job_api = "/external-job-api"

// EnableLogging controls whether the package emits log output. Default true.
//
// Use SetEnableLogging and LoggingEnabled rather than touching this directly:
// consumers read it on every job, so reading or writing the variable itself
// while a subscription is running races with them.
var EnableLogging = true

// SetEnableLogging sets the package logging flag.
func SetEnableLogging(enabled bool) {
	configMu.Lock()
	defer configMu.Unlock()
	EnableLogging = enabled
}

// LoggingEnabled reports whether the package is currently emitting log output.
// Use it instead of reading EnableLogging directly, which races with consumers.
func LoggingEnabled() bool {
	return loggingEnabled()
}

// loggingEnabled reports whether the package should emit log output. Consumers
// go through this rather than reading EnableLogging directly so that a
// SetEnableLogging call made while they are running is not a data race.
func loggingEnabled() bool {
	configMu.RLock()
	defer configMu.RUnlock()
	return EnableLogging
}

// Acquire_jobs performs a POST to the acquire jobs endpoint (/acquire/jobs) with a JSON body.
func Acquire_jobs(reqBody AcquireRequest) (jobs []interface{}, body string, status int, err error) {
	full := reqBody.URL + job_api + "/acquire/jobs"
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, "", -1, err
	}
	status, bodyBytes, err := restPost(full, payload)
	if err != nil {
		return nil, "", status, &WorkerError{Operation: OperationAcquire, Err: err}
	}

	// Check the status before decoding. Otherwise an auth failure or an engine
	// error surfaces only as a JSON decoding error, with neither the status nor
	// the body to diagnose it from. Exactly 200, as the other clients require.
	if status != 200 {
		return nil, string(bodyBytes), status, &WorkerError{
			Operation: OperationAcquire,
			Status:    status,
			Body:      summarize(bodyBytes),
		}
	}

	var parsed []interface{}
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, string(bodyBytes), status, &WorkerError{
			Operation: OperationAcquire,
			Status:    status,
			Body:      summarize(bodyBytes),
			Err:       fmt.Errorf("could not decode acquired jobs: %w", err),
		}
	}
	return parsed, string(bodyBytes), status, nil
}

// List_jobs performs a single GET to the jobs endpoint and returns the status and raw response body.
func List_jobs(url string) (status int, body string, err error) {
	full := url + job_api + "/jobs"
	status, bodyBytes, err := restGet(full)
	if err != nil {
		return -1, "", err
	}
	return status, string(bodyBytes), nil
}
