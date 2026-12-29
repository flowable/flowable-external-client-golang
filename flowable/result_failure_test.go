package flowable_test

import (
	"sync"
	"testing"
	"time"

	"github.com/flowable/flowable-external-client-golang/flowable"
)

// waitFor polls until cond holds, or gives up.
func waitFor(cond func() bool, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// runOneJob hands a single job to the handler and waits for the engine to stop
// receiving requests for it.
func runOneJob(t *testing.T, e *fakeEngine, handler flowable.ResponseHandler) {
	t.Helper()
	e.queueJobs("JOB-1")
	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: e.url(), WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
	}, handler)
	defer func() { _ = sub.Unsubscribe() }()

	// Let the result, and anything that follows it, land.
	waitFor(func() bool { return len(e.attempted("complete")) > 0 }, 5*time.Second)
	time.Sleep(200 * time.Millisecond)
}

func succeed(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
	return flowable.HandlerSuccess, nil
}

// TestRejectedResultFailsTheJob covers the case that would otherwise never end:
// a result the engine refuses outright repeats identically on every
// redelivery, so unless the job is failed its lock simply expires and the same
// job comes back for ever with its retries untouched.
func TestRejectedResultFailsTheJob(t *testing.T) {
	e := newFakeEngine(t)
	e.statusByOperation = map[string]int{"complete": 400, "fail": 204}

	runOneJob(t, e, succeed)

	if n := len(e.accepted("fail")); n != 1 {
		t.Errorf("accepted failures = %d, want 1: a refused result must use up a retry", n)
	}
}

// TestRefusedFailureIsNotMistakenForSuccess guards the test itself: counting
// that a failure was attempted says nothing about whether it was taken.
func TestRefusedFailureIsNotMistakenForSuccess(t *testing.T) {
	e := newFakeEngine(t)
	e.statusByOperation = map[string]int{"complete": 400, "fail": 400}

	runOneJob(t, e, succeed)

	if len(e.attempted("fail")) != 1 {
		t.Fatalf("a failure should still have been attempted")
	}
	if n := len(e.accepted("fail")); n != 0 {
		t.Errorf("accepted failures = %d, want 0 when the engine refuses them too", n)
	}
}

func TestOnlyUnacceptableResultsFailTheJob(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		wantFailed bool
		why        string
	}{
		{"BadRequest", 400, true, "the engine read the result and refused its content"},
		{"Unauthorized", 401, false, "failing it would be refused for the same reason"},
		{"NotFound", 404, false, "the job is already gone"},
		{"Conflict", 409, false, "someone else holds the lock"},
		{"ServerError", 500, false, "the engine may have applied it already"},
		{"BadGateway", 502, false, "the engine may have applied it already"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFakeEngine(t)
			e.statusByOperation = map[string]int{"complete": tc.status, "fail": 204}

			runOneJob(t, e, succeed)

			failed := len(e.attempted("fail")) > 0
			if failed != tc.wantFailed {
				t.Errorf("HTTP %d: job failed = %v, want %v (%s)", tc.status, failed, tc.wantFailed, tc.why)
			}
		})
	}
}

// TestResultThatNeverLeftFailsTheJob covers a failure before anything was sent:
// nothing reached the engine, so the job is untouched and still ours.
func TestResultThatNeverLeftFailsTheJob(t *testing.T) {
	e := newFakeEngine(t)

	runOneJob(t, e, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		// A channel cannot be encoded as JSON, so the result never gets sent.
		return flowable.HandlerSuccess, &flowable.HandlerResult{
			Variables: []flowable.HandlerVariable{{Name: "bad", Type: "string", Value: make(chan int)}},
		}
	})

	if len(e.attempted("complete")) != 0 {
		t.Errorf("nothing should have been sent")
	}
	if n := len(e.accepted("fail")); n != 1 {
		t.Errorf("accepted failures = %d, want 1: nothing was sent, so the job is still ours", n)
	}
}

// TestLockDurationDefaults covers an acquire with no lock duration: the engine
// rejects one ("lockDuration is required"), so leaving it out would poll into a
// 400 for ever.
func TestLockDurationDefaults(t *testing.T) {
	e := newFakeEngine(t)
	e.queueJobs("JOB-1")

	var mu sync.Mutex
	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: e.url(), WorkerId: "worker1", Topic: "t", // no LockDuration
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
	}, succeed)
	defer func() { _ = sub.Unsubscribe() }()

	if !waitFor(func() bool { return len(e.attempted("acquire")) > 0 }, 5*time.Second) {
		t.Fatal("no acquire was made")
	}
	mu.Lock()
	defer mu.Unlock()
	acquire := e.attempted("acquire")[0].body
	if got, _ := acquire["lockDuration"].(string); got == "" {
		t.Error("lockDuration was left empty; the engine requires one")
	}
	// Zero is not a smaller request, it is no request: the engine returns
	// nothing and reports nothing, so a worker would look simply idle.
	if got, _ := acquire["numberOfRetries"].(float64); got < 1 {
		t.Errorf("numberOfRetries = %v; asking for zero returns no jobs at all", got)
	}
}
