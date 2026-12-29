package flowable

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// SubscribeOptions configures a subscription. It separates the runtime concerns
// (concurrency, polling, shutdown) from the acquire request wire format.
type SubscribeOptions struct {
	// Connection settings.
	//
	// URL is per subscription, but the credentials, headers and HTTP client it
	// uses are not: those are package-wide, set with SetAuth, SetBearerToken,
	// SetDefaultHeader and SetHTTPClient. A process therefore talks to one
	// engine as one identity, which is what a worker normally is. Pointing two
	// subscriptions at different engines will not give them different
	// credentials.
	URL      string
	WorkerId string

	// Acquire parameters
	Topic           string
	ScopeType       string
	LockDuration    string
	NumberOfTasks   int
	NumberOfRetries int

	// PollingInterval is how long a consumer waits before polling again when an
	// acquire returned no jobs. While jobs keep being returned the consumer polls
	// again immediately, so a backlog is drained at full speed.
	PollingInterval time.Duration

	// Concurrency is the number of independent consumers to run. Each consumer
	// polls and locks its own jobs, so no coordination between them is needed.
	// Jobs within a single acquired batch are processed sequentially by the
	// consumer that acquired them; raise Concurrency, not NumberOfTasks, to
	// process more jobs at the same time.
	Concurrency int

	// ShutdownTimeout bounds how long Unsubscribe waits for consumers to finish
	// their in-flight job before giving up and returning an error.
	ShutdownTimeout time.Duration

	// OnError, if set, is called when the subscriber could not acquire jobs or
	// could not get the engine to accept a job result. Without it these are only
	// logged, so a rejected result - which leaves the job locked until its lock
	// expires, after which another worker runs it again - passes unnoticed.
	//
	// The subscription is passed in so that a problem that will not clear, such
	// as a 401, can stop it: call sub.Stop(), not sub.Unsubscribe(). Taking it as
	// an argument also avoids having to capture the value SubscribeWithOptions
	// returns, which consumers may call back into before it has been assigned.
	//
	// It is called on the consumer's goroutine, so it should return quickly and
	// must be safe for concurrent use. A panic inside it is recovered.
	OnError func(sub *Subscription, err WorkerError)
}

const (
	defaultPollingInterval = 30 * time.Second
	defaultShutdownTimeout = 30 * time.Second
	// The engine rejects an acquire without one ("lockDuration is required"),
	// so a caller who leaves it out would otherwise poll into a 400 for ever.
	// Matches the Java client's default.
	defaultLockDuration = "PT5M"
	// Asking for zero is not a smaller request, it is no request: the engine
	// hands back nothing and says nothing, so a caller who left this out would
	// see a worker that polls for ever and never picks anything up. Matches the
	// Java client's default.
	defaultNumberOfRetries = 5
)

// withDefaults returns a copy of the options with unset values filled in.
func (o SubscribeOptions) withDefaults() SubscribeOptions {
	if o.Concurrency < 1 {
		o.Concurrency = 1
	}
	if o.NumberOfTasks < 1 {
		o.NumberOfTasks = 1
	}
	if o.LockDuration == "" {
		o.LockDuration = defaultLockDuration
	}
	if o.NumberOfRetries < 1 {
		o.NumberOfRetries = defaultNumberOfRetries
	}
	if o.PollingInterval <= 0 {
		o.PollingInterval = defaultPollingInterval
	}
	if o.ShutdownTimeout <= 0 {
		o.ShutdownTimeout = defaultShutdownTimeout
	}
	return o
}

// workerIdFor returns the worker id used by consumer index. With a single
// consumer the configured worker id is used unchanged; when several consumers
// run, each gets a distinct suffix so a held lock can be traced back to the
// consumer holding it.
func (o SubscribeOptions) workerIdFor(index int) string {
	if o.Concurrency <= 1 {
		return o.WorkerId
	}
	return fmt.Sprintf("%s-c%d", o.WorkerId, index)
}

// acquireRequest builds the wire request for a consumer.
func (o SubscribeOptions) acquireRequest(workerId string) AcquireRequest {
	return AcquireRequest{
		Topic:           o.Topic,
		LockDuration:    o.LockDuration,
		NumberOfTasks:   o.NumberOfTasks,
		NumberOfRetries: o.NumberOfRetries,
		WorkerId:        workerId,
		ScopeType:       o.ScopeType,
		URL:             o.URL,
		Interval:        o.PollingInterval,
	}
}

// Subscription is a running set of consumers. It is created by
// SubscribeWithOptions and stopped with Unsubscribe.
type Subscription struct {
	opts    SubscribeOptions
	handler ResponseHandler
	// stopping is closed by Stop to tell consumers to wind up.
	stopping chan struct{}
	// finished is closed once every consumer has returned.
	finished chan struct{}
	wg       sync.WaitGroup
	stopOnce sync.Once

	// mu guards drainUntil and stopRequested, which Stop and Unsubscribe both
	// change and must change together: clearing the drain and recording the
	// stop in separate steps lets a concurrent Unsubscribe put the drain back.
	mu sync.Mutex
	// stopRequested mirrors the stopping channel, so the decision in
	// Unsubscribe is made under the same lock that Stop holds.
	stopRequested bool
	// drainUntil is how long a stopping consumer may keep working through a
	// batch it already holds. The zero time means stop at the next job.
	drainUntil time.Time
}

// SubscribeWithOptions starts opts.Concurrency consumers and returns
// immediately. Each consumer independently acquires and locks jobs, invokes the
// handler for each job in the batch in turn, and polls again straight away while
// jobs keep arriving. Call Unsubscribe to stop them.
func SubscribeWithOptions(opts SubscribeOptions, handler ResponseHandler) *Subscription {
	s := &Subscription{
		opts:     opts.withDefaults(),
		handler:  handler,
		stopping: make(chan struct{}),
		finished: make(chan struct{}),
	}

	for i := 1; i <= s.opts.Concurrency; i++ {
		s.wg.Add(1)
		go s.consume(i)
	}

	go func() {
		s.wg.Wait()
		close(s.finished)
	}()

	return s
}

// Subscribe polls the given URL and invokes the handler when jobs are available.
//
// Deprecated: use SubscribeWithOptions, which supports concurrency and clean
// shutdown. Subscribe runs a single consumer and blocks forever, matching the
// previous behaviour of this function.
func Subscribe(acquireReq AcquireRequest, handler ResponseHandler) {
	s := SubscribeWithOptions(SubscribeOptions{
		URL:             acquireReq.URL,
		WorkerId:        acquireReq.WorkerId,
		Topic:           acquireReq.Topic,
		ScopeType:       acquireReq.ScopeType,
		LockDuration:    acquireReq.LockDuration,
		NumberOfTasks:   acquireReq.NumberOfTasks,
		NumberOfRetries: acquireReq.NumberOfRetries,
		PollingInterval: acquireReq.Interval,
	}, handler)
	s.wg.Wait()
}

// Stop signals every consumer to finish the job it is working on and return,
// then returns straight away without waiting for them.
//
// Use it instead of Unsubscribe when stopping from inside OnError. That callback
// runs on a consumer's goroutine, and Unsubscribe waits for every consumer to
// finish - including the one parked in the callback - so it would stall until
// ShutdownTimeout elapsed and then report a failure that had not happened.
//
// It is safe to call more than once, and from any goroutine.
func (s *Subscription) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Something that stops a draining worker, such as the engine refusing to
	// talk to it, is a reason to put the batch down rather than keep going.
	s.drainUntil = time.Time{}
	s.stopRequested = true
	s.stopOnce.Do(func() { close(s.stopping) })
}

// mayKeepDrainining reports whether a stopping consumer may still start the
// next job in the batch it already holds.
func (s *Subscription) mayKeepDraining() bool {
	s.mu.Lock()
	until := s.drainUntil
	s.mu.Unlock()
	return !until.IsZero() && time.Now().Before(until)
}

// Done returns a channel that is closed once every consumer has returned, which
// happens after Stop or Unsubscribe. Select on it to notice that a subscription
// has wound up: a process that has stopped its subscription but keeps waiting on
// something else is alive and doing no work, which is harder to spot than a
// process that exited.
func (s *Subscription) Done() <-chan struct{} {
	return s.finished
}

// Unsubscribe signals every consumer to stop and waits for them to finish the
// job they are currently processing. It returns an error if they do not finish
// within ShutdownTimeout. It is safe to call more than once.
//
// Do not call it from inside OnError; call Stop there instead.
//
// Two limits are deliberate. A consumer is only interrupted between jobs, so
// jobs left unprocessed in an acquired batch stay locked until LockDuration
// expires and are then handed to another worker. And an HTTP request already in
// flight is not cancelled, so a consumer waiting on an unresponsive engine does
// not return until the HTTP client's timeout elapses; size ShutdownTimeout
// above that timeout, not just above the slowest handler.
func (s *Subscription) Unsubscribe() error {
	// Rather than abandoning the batch they already hold, let consumers work
	// through it for as long as this is prepared to wait. Whatever is left is
	// locked until it expires, so spending the budget here avoids that where it
	// can. Set before stopping, so a consumer cannot see the stop without it.
	s.mu.Lock()
	if !s.stopRequested {
		s.drainUntil = time.Now().Add(s.opts.ShutdownTimeout)
	}
	s.stopRequested = true
	s.stopOnce.Do(func() { close(s.stopping) })
	s.mu.Unlock()

	select {
	case <-s.finished:
		return nil
	case <-time.After(s.opts.ShutdownTimeout):
		return fmt.Errorf("consumers did not finish within %s", s.opts.ShutdownTimeout)
	}
}

// report hands a problem to OnError, or logs it when no handler is configured.
// The consumer carries on either way: there is nothing useful it can do about a
// job the engine would not accept.
func (s *Subscription) report(workerId string, err error) {
	if err == nil {
		return
	}

	werr := WorkerError{Operation: "unknown", WorkerId: workerId, Err: err}
	var typed *WorkerError
	if errors.As(err, &typed) {
		werr = *typed
		werr.WorkerId = workerId
	}

	if s.opts.OnError == nil {
		if loggingEnabled() {
			log.Printf("consumer %s: %s", workerId, werr.Error())
		}
		return
	}

	// A panic in the callback would otherwise take down the whole process.
	defer func() {
		if r := recover(); r != nil && loggingEnabled() {
			log.Printf("consumer %s: OnError panicked: %v", workerId, r)
		}
	}()
	s.opts.OnError(s, werr)
}

// stopped reports whether Unsubscribe has been called, without blocking.
func (s *Subscription) stopped() bool {
	select {
	case <-s.stopping:
		return true
	default:
		return false
	}
}

// idle waits for the polling interval and reports whether the wait completed.
// It returns false as soon as Unsubscribe is called, so an idle consumer does
// not hold up shutdown for the remainder of its interval.
func (s *Subscription) idle() bool {
	select {
	case <-s.stopping:
		return false
	case <-time.After(s.opts.PollingInterval):
		return true
	}
}

// consume is the poll-and-invoke loop run by a single consumer. Acquiring and
// processing happen on the same goroutine, so a consumer never polls while it
// still has work in hand.
func (s *Subscription) consume(index int) {
	defer s.wg.Done()

	workerId := s.opts.workerIdFor(index)
	req := s.opts.acquireRequest(workerId)

	for {
		if s.stopped() {
			return
		}

		jobs, _, status, err := Acquire_jobs(req)
		if err != nil {
			s.report(workerId, err)
			if !s.idle() {
				return
			}
			continue
		}

		if len(jobs) == 0 {
			if !s.idle() {
				return
			}
			continue
		}

		for _, job := range jobs {
			// Stop between jobs rather than mid-job, but keep working through a
			// batch already in hand while Unsubscribe is still prepared to wait.
			// Anything not reached stays locked until LockDuration expires,
			// after which the engine hands it to another worker.
			if s.stopped() && !s.mayKeepDraining() {
				return
			}
			s.invokeJob(workerId, job, status)
		}

		// No wait here: jobs were returned, so poll again straight away.
	}
}

// invokeJob hands a single job to the handler and reports the result.
func (s *Subscription) invokeJob(workerId string, job interface{}, status int) {
	jobBytes, err := json.Marshal(job)
	if err != nil {
		s.report(workerId, &WorkerError{
			Operation: OperationAcquire,
			Err:       fmt.Errorf("could not serialize acquired job: %w", err),
		})
		return
	}

	jobId := extractJobId(jobBytes)

	// A panic in the handler would otherwise bring down the whole process, not
	// just this consumer. Fail the job and carry on instead.
	defer func() {
		if r := recover(); r != nil {
			if loggingEnabled() {
				log.Printf("consumer %s: handler panicked on job %s: %v", workerId, jobId, r)
			}
			s.report(workerId, handle_worker_response(s.opts.URL, workerId, jobId, HandlerFail, &HandlerResult{
				WorkerId:  workerId,
				ErrorCode: fmt.Sprintf("panic: %v", r),
			}))
		}
	}()

	resStatus, resObj := s.handler(status, string(jobBytes))
	if err := handle_worker_response(s.opts.URL, workerId, jobId, resStatus, resObj); err != nil {
		s.report(workerId, err)
		// Nothing to fail if the job carried no id: that failure would be the
		// same one again.
		if jobId != "" && shouldFailJob(err) {
			// The job is still ours and this result will fail the same way every
			// time, so fail it rather than letting the lock expire and the same
			// job come back for ever without ever using a retry.
			s.report(workerId, handle_worker_response(s.opts.URL, workerId, jobId, HandlerFail, &HandlerResult{
				WorkerId:  workerId,
				ErrorCode: "resultRejected",
			}))
		}
	}
}

// extractJobId pulls the job id out of an acquired job, if present.
func extractJobId(jobBytes []byte) string {
	var jobMap map[string]interface{}
	if err := json.Unmarshal(jobBytes, &jobMap); err != nil {
		return ""
	}
	if id, ok := jobMap["id"].(string); ok && id != "" {
		return id
	}
	if jid, ok := jobMap["jobId"].(string); ok && jid != "" {
		return jid
	}
	if idnum, ok := jobMap["id"].(float64); ok {
		return fmt.Sprintf("%.0f", idnum)
	}
	return ""
}
