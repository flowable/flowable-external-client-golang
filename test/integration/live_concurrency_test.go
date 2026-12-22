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
