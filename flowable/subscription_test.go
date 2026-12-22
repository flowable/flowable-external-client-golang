package flowable_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flowable/flowable-external-client-golang/flowable"
)

func TestWorkerIdOnCompletion(t *testing.T) {
	var (
		mu            sync.Mutex
		acquireIds    []string
		completeIds   []string
		served        bool
		gotCompletion = make(chan struct{})
		once          sync.Once
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]interface{}
		_ = json.Unmarshal(body, &parsed)
		id, _ := parsed["workerId"].(string)

		mu.Lock()
		defer mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/acquire/jobs"):
			acquireIds = append(acquireIds, id)
			if served {
				_, _ = w.Write([]byte(`[]`)) // drain to empty
				return
			}
			served = true
			_, _ = w.Write([]byte(`[{"id":"JOB-1"}]`))
		case strings.HasSuffix(r.URL.Path, "/complete"):
			completeIds = append(completeIds, id)
			w.WriteHeader(204)
			once.Do(func() { close(gotCompletion) })
		default:
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL:             srv.URL,
		WorkerId:        "worker1",
		Topic:           "t",
		LockDuration:    "PT5M",
		Concurrency:     2, // triggers the -cN suffix
		PollingInterval: 50 * time.Millisecond,
		ShutdownTimeout: 5 * time.Second,
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		// A handler that populates WorkerId itself, as the sample struct invites
		return flowable.HandlerSuccess, &flowable.HandlerResult{WorkerId: "worker1"}
	})

	select {
	case <-gotCompletion:
	case <-time.After(5 * time.Second):
		t.Fatal("no completion received")
	}
	_ = sub.Unsubscribe()

	mu.Lock()
	defer mu.Unlock()
	t.Logf("acquire locked as: %v", acquireIds[:1])
	t.Logf("complete sent as:  %v", completeIds)
	if completeIds[0] != acquireIds[0] {
		t.Errorf("MISMATCH: job locked by %q but completed as %q", acquireIds[0], completeIds[0])
	}
}

// TestSetEnableLoggingDuringSubscription toggles the logging flag while
// consumers are running. It is only meaningful under -race: before the flag was
// guarded, the concurrent write against the consumers' reads was a data race.
func TestSetEnableLoggingDuringSubscription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/acquire/jobs") {
			_, _ = w.Write([]byte(`[{"id":"JOB-1"}]`))
			return
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()

	defer flowable.SetEnableLogging(true)
	flowable.SetEnableLogging(false)

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL:             srv.URL,
		WorkerId:        "worker1",
		Topic:           "t",
		LockDuration:    "PT5M",
		Concurrency:     4,
		PollingInterval: 10 * time.Millisecond,
		ShutdownTimeout: 5 * time.Second,
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})

	deadline := time.Now().Add(250 * time.Millisecond)
	for i := 0; time.Now().Before(deadline); i++ {
		flowable.SetEnableLogging(i%2 == 0)
	}

	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}
}

// TestOnErrorReportsRejectedResult checks that a result the engine refuses is
// surfaced to the caller rather than only logged. The job stays locked when this
// happens, so a silent failure means the work is quietly done twice.
func TestOnErrorReportsRejectedResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/acquire/jobs") {
			_, _ = w.Write([]byte(`[{"id":"JOB-1"}]`))
			return
		}
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"message":"job is locked by another worker"}`))
	}))
	defer srv.Close()

	var (
		mu     sync.Mutex
		errs   []flowable.WorkerError
		gotOne = make(chan struct{})
		once   sync.Once
	)

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
		OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
			mu.Lock()
			errs = append(errs, e)
			mu.Unlock()
			once.Do(func() { close(gotOne) })
		},
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})

	select {
	case <-gotOne:
	case <-time.After(5 * time.Second):
		t.Fatal("rejected completion was never reported")
	}
	_ = sub.Unsubscribe()

	mu.Lock()
	defer mu.Unlock()
	e := errs[0]
	if e.Operation != flowable.OperationComplete {
		t.Errorf("Operation = %q, want %q", e.Operation, flowable.OperationComplete)
	}
	if e.JobId != "JOB-1" {
		t.Errorf("JobId = %q, want JOB-1", e.JobId)
	}
	if e.WorkerId != "worker1" {
		t.Errorf("WorkerId = %q, want worker1", e.WorkerId)
	}
	if e.Status != 409 {
		t.Errorf("Status = %d, want 409", e.Status)
	}
	if !strings.Contains(e.Body, "locked by another worker") {
		t.Errorf("Body = %q, want the engine's message", e.Body)
	}
	t.Logf("reported: %s", e.Error())
}

// TestOnErrorReportsAcquireStatus checks that an unauthorized acquire is
// reported with its status and body, rather than as a bare JSON decoding error.
func TestOnErrorReportsAcquireStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
	}))
	defer srv.Close()

	gotOne := make(chan flowable.WorkerError, 1)
	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
		OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
			select {
			case gotOne <- e:
			default:
			}
		},
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})
	defer func() { _ = sub.Unsubscribe() }()

	select {
	case e := <-gotOne:
		if e.Operation != flowable.OperationAcquire {
			t.Errorf("Operation = %q, want %q", e.Operation, flowable.OperationAcquire)
		}
		if e.Status != 401 {
			t.Errorf("Status = %d, want 401", e.Status)
		}
		if !strings.Contains(e.Body, "Unauthorized") {
			t.Errorf("Body = %q, want the engine's message", e.Body)
		}
		t.Logf("reported: %s", e.Error())
	case <-time.After(5 * time.Second):
		t.Fatal("unauthorized acquire was never reported")
	}
}

// TestOnErrorPanicDoesNotKillConsumer checks that a panicking callback is
// contained, since it runs on the consumer's goroutine.
func TestOnErrorPanicDoesNotKillConsumer(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer srv.Close()

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
		OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
			atomic.AddInt32(&calls, 1)
			panic("callback blew up")
		},
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})

	time.Sleep(150 * time.Millisecond)
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe after panicking callback: %v", err)
	}
	if n := atomic.LoadInt32(&calls); n < 2 {
		t.Errorf("callback called %d times; consumer did not survive the first panic", n)
	}
}

// TestLoggingEnabledGetter exercises the public getter alongside a concurrent
// setter; meaningful under -race.
func TestLoggingEnabledGetter(t *testing.T) {
	defer flowable.SetEnableLogging(true)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			flowable.SetEnableLogging(i%2 == 0)
		}
	}()
	for i := 0; i < 1000; i++ {
		_ = flowable.LoggingEnabled()
	}
	<-done
}

// TestStopFromCallbackDoesNotStall covers the obvious reaction to an error that
// will never clear, such as a 401: stop the subscription from the callback.
// Unsubscribe would wait on the very consumer running the callback, so Stop
// exists to signal without waiting.
func TestStopFromCallbackDoesNotStall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
	}))
	defer srv.Close()

	stopped := make(chan time.Duration, 1)

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond,
		ShutdownTimeout: 10 * time.Second,
		OnError: func(sub *flowable.Subscription, e flowable.WorkerError) {
			start := time.Now()
			sub.Stop()
			select {
			case stopped <- time.Since(start):
			default:
			}
		},
	}, func(int, string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})

	select {
	case took := <-stopped:
		if took > time.Second {
			t.Errorf("Stop() from inside OnError took %s; it must not wait", took)
		}
		t.Logf("Stop() from inside OnError returned in %s", took.Round(time.Microsecond))
	case <-time.After(5 * time.Second):
		t.Fatal("OnError never ran")
	}

	// The consumers should already be on their way out.
	start := time.Now()
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe after Stop: %v", err)
	}
	t.Logf("Unsubscribe() after Stop() returned in %s", time.Since(start).Round(time.Millisecond))
}

// TestResultErrorKeepsJobDetails checks that a result that could not even be
// encoded still reports which job it was, since that job stays locked.
func TestResultErrorKeepsJobDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/acquire/jobs") {
			_, _ = w.Write([]byte(`[{"id":"JOB-7"}]`))
			return
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()

	gotOne := make(chan flowable.WorkerError, 1)
	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
		OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
			select {
			case gotOne <- e:
			default:
			}
		},
	}, func(int, string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		// A channel cannot be encoded as JSON, so the result never gets sent.
		return flowable.HandlerSuccess, &flowable.HandlerResult{
			Variables: []flowable.HandlerVariable{{Name: "bad", Value: make(chan int)}},
		}
	})
	defer func() { _ = sub.Unsubscribe() }()

	select {
	case e := <-gotOne:
		if e.JobId != "JOB-7" {
			t.Errorf("JobId = %q, want JOB-7 so the job can be reconciled", e.JobId)
		}
		if e.Operation != flowable.OperationComplete {
			t.Errorf("Operation = %q, want %q", e.Operation, flowable.OperationComplete)
		}
		if e.WorkerId != "worker1" {
			t.Errorf("WorkerId = %q, want worker1", e.WorkerId)
		}
		if e.Unknown {
			t.Error("Unknown = true, but the result was never sent")
		}
		t.Logf("reported: %s", e.Error())
	case <-time.After(5 * time.Second):
		t.Fatal("encoding failure was never reported")
	}
}

// TestTransportFailureOutcomeIsUnknown checks that a lost response is reported
// as an unknown outcome, not as a definite rejection: the engine may have
// applied the result.
func TestTransportFailureOutcomeIsUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/acquire/jobs") {
			_, _ = w.Write([]byte(`[{"id":"JOB-9"}]`))
			return
		}
		panic(http.ErrAbortHandler) // drop the connection, losing the response
	}))
	defer srv.Close()

	gotOne := make(chan flowable.WorkerError, 1)
	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
		OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
			select {
			case gotOne <- e:
			default:
			}
		},
	}, func(int, string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})
	defer func() { _ = sub.Unsubscribe() }()

	select {
	case e := <-gotOne:
		if !e.Unknown {
			t.Error("Unknown = false, but the response was lost so the outcome cannot be known")
		}
		if e.Status != 0 {
			t.Errorf("Status = %d, want 0 for a request that did not complete", e.Status)
		}
		if e.JobId != "JOB-9" {
			t.Errorf("JobId = %q, want JOB-9", e.JobId)
		}
		t.Logf("reported: %s", e.Error())
	case <-time.After(5 * time.Second):
		t.Fatal("lost response was never reported")
	}
}

// TestDoneClosesWhenConsumersExit covers the case the sample now handles: a
// subscription that stops itself from OnError. Without a signal, a process
// waiting on something else stays alive with no workers.
func TestDoneClosesWhenConsumersExit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401) // never going to clear
	}))
	defer srv.Close()

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		Concurrency:     3,
		PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
		OnError: func(sub *flowable.Subscription, e flowable.WorkerError) {
			sub.Stop()
		},
	}, func(int, string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		return flowable.HandlerSuccess, nil
	})

	select {
	case <-sub.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done() never closed after the subscription stopped itself")
	}

	// Done means every consumer has returned, so Unsubscribe is immediate.
	start := time.Now()
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe after Done: %v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("Unsubscribe took %s after Done() closed; consumers should already be gone", took)
	}
}

// TestServerErrorOutcomeIsUnknown checks that a 5xx is reported as an unknown
// outcome: the engine may have applied the result and then failed on the way
// back, so treating it as a rejection risks compensating for work that
// succeeded. A 4xx stays a definite rejection.
func TestServerErrorOutcomeIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		status      int
		wantUnknown bool
	}{
		{400, false},
		{401, false},
		{409, false},
		{500, true},
		{502, true},
		{503, true},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/acquire/jobs") {
					_, _ = w.Write([]byte(`[{"id":"JOB-1"}]`))
					return
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			gotOne := make(chan flowable.WorkerError, 1)
			sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
				URL: srv.URL, WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
				PollingInterval: 10 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
				OnError: func(_ *flowable.Subscription, e flowable.WorkerError) {
					if e.Operation == flowable.OperationComplete {
						select {
						case gotOne <- e:
						default:
						}
					}
				},
			}, func(int, string) (flowable.HandlerStatus, *flowable.HandlerResult) {
				return flowable.HandlerSuccess, nil
			})
			defer func() { _ = sub.Unsubscribe() }()

			select {
			case e := <-gotOne:
				if e.Unknown != tc.wantUnknown {
					t.Errorf("HTTP %d: Unknown = %v, want %v", tc.status, e.Unknown, tc.wantUnknown)
				}
				t.Logf("HTTP %d -> %s", tc.status, e.Error())
			case <-time.After(5 * time.Second):
				t.Fatalf("HTTP %d was never reported", tc.status)
			}
		})
	}
}
