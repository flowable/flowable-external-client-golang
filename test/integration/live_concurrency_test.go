package integration_test

import (
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flowable/flowable-external-client-golang/flowable"
)

// TestConcurrencySmoke runs against a live engine (no VCR). PollingInterval is
// deliberately long: if the consumer did not poll again immediately while jobs
// remain, the run would take minutes instead of seconds.
func TestConcurrencySmoke(t *testing.T) {
	if os.Getenv("FLOWABLE_LIVE") == "" {
		t.Skip("set FLOWABLE_LIVE=1 (and FLOWABLE_URL if not the default) to run against a live engine")
	}

	const (
		jobCount    = 12
		concurrency = 4
		handlerTime = 1 * time.Second
	)

	deploymentID := deployProcess(t, "externalWorkerProcess.bpmn")
	defer deleteDeployment(t, deploymentID)
	defID := getProcessDefinitionID(t, deploymentID)

	wanted := make(map[string]bool, jobCount)
	for i := 0; i < jobCount; i++ {
		wanted[startProcess(t, defID)] = true
	}

	var (
		mu        sync.Mutex
		seenJobs  = map[string]int{}
		completed int
		inFlight  int32
		maxFlight int32
		allDone   = make(chan struct{})
		closeOnce sync.Once
	)

	start := time.Now()

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		Topic:           "myTopic",
		ScopeType:       "bpmn",
		LockDuration:    "PT5M",
		NumberOfTasks:   1,
		NumberOfRetries: 5,
		WorkerId:        "smoke-worker",
		URL:             baseURL,
		PollingInterval: 30 * time.Second, // long on purpose: proves the drain loop
		Concurrency:     concurrency,
		ShutdownTimeout: 30 * time.Second,
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		cur := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&maxFlight)
			if cur <= old || atomic.CompareAndSwapInt32(&maxFlight, old, cur) {
				break
			}
		}
		defer atomic.AddInt32(&inFlight, -1)

		var job map[string]interface{}
		_ = json.Unmarshal([]byte(body), &job)
		pid, _ := job["processInstanceId"].(string)
		jobID, _ := job["id"].(string)

		time.Sleep(handlerTime)

		if wanted[pid] {
			mu.Lock()
			seenJobs[jobID]++
			completed++
			if completed == jobCount {
				closeOnce.Do(func() { close(allDone) })
			}
			mu.Unlock()
		}
		return flowable.HandlerSuccess, nil
	})
	defer func() { _ = sub.Unsubscribe() }()

	select {
	case <-allDone:
	case <-time.After(60 * time.Second):
		mu.Lock()
		got := completed
		mu.Unlock()
		t.Fatalf("timed out: completed %d/%d jobs in %s", got, jobCount, time.Since(start))
	}
	elapsed := time.Since(start)

	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}
	shutdown := time.Since(start) - elapsed

	for jobID, n := range seenJobs {
		if n != 1 {
			t.Errorf("job %s processed %d times, want exactly 1", jobID, n)
		}
	}

	sequential := time.Duration(jobCount) * handlerTime
	if elapsed >= sequential {
		t.Errorf("took %s; sequential would be ~%s, so no parallelism happened", elapsed, sequential)
	}
	if maxFlight < 2 {
		t.Errorf("max observed concurrent handlers = %d, want >= 2", maxFlight)
	}

	t.Logf("%d jobs, concurrency=%d, %s handler: elapsed %s (sequential ~%s), max in flight %d, shutdown %s",
		jobCount, concurrency, handlerTime, elapsed.Round(10*time.Millisecond), sequential, maxFlight, shutdown.Round(10*time.Millisecond))
}

// TestRejectedResultUsesUpARetry is why a refused result is failed rather than
// left alone: a callback sending an unusable variable is refused with a 400
// every time, so unless the job is failed its lock simply expires and the same
// job comes back with its retries untouched, for ever.
func TestRejectedResultUsesUpARetry(t *testing.T) {
	if os.Getenv("FLOWABLE_LIVE") == "" {
		t.Skip("set FLOWABLE_LIVE=1 (and FLOWABLE_URL if not the default) to run against a live engine")
	}

	deploymentID := deployProcess(t, "externalWorkerProcess.bpmn")
	defer deleteDeployment(t, deploymentID)
	defID := getProcessDefinitionID(t, deploymentID)
	processInstanceID := startProcess(t, defID)
	var (
		mu       sync.Mutex
		reported []flowable.WorkerError
		handled  = make(chan struct{})
		once     sync.Once
	)

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: baseURL, Topic: "myTopic", ScopeType: "bpmn",
		WorkerId: "live-retry-worker", LockDuration: "PT5M",
		PollingInterval: 500 * time.Millisecond, ShutdownTimeout: 30 * time.Second,
		OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
			mu.Lock()
			reported = append(reported, e)
			mu.Unlock()
		},
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		var job struct {
			ProcessInstanceId string `json:"processInstanceId"`
		}
		_ = json.Unmarshal([]byte(body), &job)
		if job.ProcessInstanceId != processInstanceID {
			return flowable.HandlerSuccess, nil
		}
		once.Do(func() { close(handled) })
		// "integer" with a value the engine cannot convert.
		return flowable.HandlerSuccess, &flowable.HandlerResult{
			Variables: []flowable.HandlerVariable{{Name: "bad", Type: "integer", Value: "not-a-number"}},
		}
	})
	defer func() { _ = sub.Unsubscribe() }()

	select {
	case <-handled:
	case <-time.After(60 * time.Second):
		t.Fatal("the job was never handled")
	}

	// Wait for the refusal to be reported and the failure to land.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(reported)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = sub.Unsubscribe()

	mu.Lock()
	defer mu.Unlock()
	if len(reported) == 0 {
		t.Fatal("the refused result was never reported")
	}
	if reported[0].Status != 400 {
		t.Errorf("reported status = %d, want 400", reported[0].Status)
	}

	job := externalJobForInstance(t, processInstanceID)
	if job == nil {
		t.Fatal("the job disappeared")
	}
	retries, _ := job["retries"].(float64)
	if retries >= 3 {
		t.Errorf("retries = %.0f, want fewer than 3: the refused result did not use one up", retries)
	}
	if owner, _ := job["lockOwner"].(string); owner != "" {
		t.Errorf("lockOwner = %q, want the lock released", owner)
	}
	t.Logf("refused result -> retries now %.0f, lock released", retries)
}

// externalJobForInstance returns the external worker job for a process
// instance, or nil if there is none.
func externalJobForInstance(t *testing.T, processInstanceID string) map[string]interface{} {
	t.Helper()
	status, body := doRequest(t, "GET", baseURL+"/external-job-api/jobs?size=100", nil, "")
	if status != 200 {
		t.Fatalf("listing jobs: status %d", status)
	}
	var result struct {
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("parsing jobs: %v", err)
	}
	for _, j := range result.Data {
		if pid, _ := j["processInstanceId"].(string); pid == processInstanceID {
			return j
		}
	}
	return nil
}

// TestDeliberateFailureRecordsItsReason checks what Flowable is actually left
// with when a handler fails a job on purpose. Sending only an error code leaves
// the job with no exception message at all, so whoever looks at it later has
// nothing to go on.
func TestDeliberateFailureRecordsItsReason(t *testing.T) {
	if os.Getenv("FLOWABLE_LIVE") == "" {
		t.Skip("set FLOWABLE_LIVE=1 (and FLOWABLE_URL if not the default) to run against a live engine")
	}

	deploymentID := deployProcess(t, "externalWorkerProcess.bpmn")
	defer deleteDeployment(t, deploymentID)
	defID := getProcessDefinitionID(t, deploymentID)
	processInstanceID := startProcess(t, defID)
	defer terminateProcess(t, processInstanceID)

	handled := make(chan struct{})
	var once sync.Once
	retries := 1

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: baseURL, Topic: "myTopic", ScopeType: "bpmn",
		WorkerId: "live-failure-worker", LockDuration: "PT5M",
		NumberOfTasks: 1, NumberOfRetries: 5,
		PollingInterval: 500 * time.Millisecond, ShutdownTimeout: 30 * time.Second,
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		var job struct {
			ProcessInstanceId string `json:"processInstanceId"`
		}
		_ = json.Unmarshal([]byte(body), &job)
		if job.ProcessInstanceId != processInstanceID {
			return flowable.HandlerSuccess, nil
		}
		once.Do(func() { close(handled) })
		return flowable.HandlerFail, &flowable.HandlerResult{
			ErrorMessage: "order service unreachable",
			ErrorDetails: "dial tcp: i/o timeout",
			Retries:      &retries,
		}
	})
	defer func() { _ = sub.Unsubscribe() }()

	select {
	case <-handled:
	case <-time.After(60 * time.Second):
		t.Fatal("the job was never handled")
	}
	_ = sub.Unsubscribe()

	var job map[string]interface{}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		job = externalJobForInstance(t, processInstanceID)
		if job != nil {
			if msg, _ := job["exceptionMessage"].(string); msg != "" {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if job == nil {
		t.Fatal("the job disappeared")
	}

	if msg, _ := job["exceptionMessage"].(string); msg != "order service unreachable" {
		t.Errorf("exceptionMessage = %q, want the reason the handler gave", msg)
	}
	if got, _ := job["retries"].(float64); got != 1 {
		t.Errorf("retries = %.0f, want 1: the handler asked for that many", got)
	}
	t.Logf("deliberate failure -> exceptionMessage=%q retries=%v",
		job["exceptionMessage"], job["retries"])
}
