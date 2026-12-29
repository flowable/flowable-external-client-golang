package flowable_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/flowable/flowable-external-client-golang/flowable"
)

// TestUnsubscribeDrainsTheBatch covers what would otherwise be stranded:
// stopping between jobs bounds shutdown, but the rest of a batch already in
// hand stays locked until LockDuration expires. Unsubscribe has a budget, so it
// spends it finishing the batch instead.
func TestUnsubscribeDrainsTheBatch(t *testing.T) {
	const batch = 6

	e := newFakeEngine(t)
	e.queueBatch("JOB-0", "JOB-1", "JOB-2", "JOB-3", "JOB-4", "JOB-5")

	var started int32
	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: e.url(), WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		NumberOfTasks:   batch,
		PollingInterval: 30 * time.Second, // long on purpose: only the batch matters
		ShutdownTimeout: 20 * time.Second,
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		atomic.AddInt32(&started, 1)
		time.Sleep(50 * time.Millisecond)
		return flowable.HandlerSuccess, nil
	})

	if !waitFor(func() bool { return atomic.LoadInt32(&started) > 0 }, 5*time.Second) {
		t.Fatal("no job was started")
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}

	if n := len(e.accepted("complete")); n != batch {
		t.Errorf("completed %d of %d; the rest of the batch was stranded", n, batch)
	}
}

// TestStopCancelsADrainUnderWay covers the other direction: something that stops
// a draining worker, typically because the engine has stopped accepting
// anything, is a reason to put the batch down rather than keep working through
// it.
func TestStopCancelsADrainUnderWay(t *testing.T) {
	const batch = 10

	e := newFakeEngine(t)
	e.queueBatch("JOB-0", "JOB-1", "JOB-2", "JOB-3", "JOB-4",
		"JOB-5", "JOB-6", "JOB-7", "JOB-8", "JOB-9")

	// Published after SubscribeWithOptions returns; a handler cannot close over
	// the value, because consumers are already running by then.
	var holder atomic.Pointer[flowable.Subscription]
	started := make(chan struct{})
	var once bool
	stopNow := make(chan struct{})

	sub := flowable.SubscribeWithOptions(flowable.SubscribeOptions{
		URL: e.url(), WorkerId: "worker1", Topic: "t", LockDuration: "PT5M",
		NumberOfTasks:   batch,
		PollingInterval: 30 * time.Second,
		ShutdownTimeout: 20 * time.Second,
	}, func(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {
		if !once {
			once = true
			close(started)
		}
		time.Sleep(50 * time.Millisecond)
		select {
		case <-stopNow:
			if s := holder.Load(); s != nil {
				s.Stop() // as an OnError handler reacting to a 401 would
			}
		default:
		}
		return flowable.HandlerSuccess, nil
	})
	holder.Store(sub)

	<-started

	// Unsubscribe first, so a drain budget is actually granted and there is
	// something for the stop to take back.
	done := make(chan error, 1)
	go func() { done <- sub.Unsubscribe() }()
	time.Sleep(100 * time.Millisecond)
	close(stopNow)

	if err := <-done; err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}

	if n := len(e.accepted("complete")); n >= batch {
		t.Errorf("completed %d of %d; Stop did not take back the drain budget", n, batch)
	}
}
