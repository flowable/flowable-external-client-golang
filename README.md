# Flowable External Worker Library for Golang

This project is licensed under the terms of the [Apache License 2.0](LICENSE)

An _External Worker Task_ in BPMN or CMMN is a task where the custom logic of that task is executed externally to Flowable, i.e. on another server.
When the process or case engine arrives at such a task, it will create an **external job**, which is exposed over the REST API.
Through this REST API, the job can be acquired and locked.
Once locked, the custom logic is responsible for signalling over REST that the work is done and the process or case can continue.

This project makes implementing such custom logic in Golang easy by implementing the low-level details of the REST API and focus on the actual custom business logic.
Integrations for other languages are also available.


## Installation

Installation is not essential as the project can be referenced using standard golang module references from your own project.

A sample main.go and simple worker implementation are provided in the project as examples.

However, the project is licensed with the Apache 2 license and can be readily cloned if you wish to make modificatiosn or customizations.

## Setup

### Authentication

There are default implementations for basic authentication and bearer tokens..
Basic Auth: `flowable.SetAuth("admin", "test")`
Bearer token: `flowable.SetBearerToken("token")`

### Job Acquisition

The **main.go** file contains the subscription options (`opts`). This is where the connection, acquire and runtime settings are declared including base url, polling interval, topic name, retry count, batch size, concurrency and shutdown timeout.


Example:

- Create the subscription options:

```
opts := flowable.SubscribeOptions{
	Topic:           "testing",
	LockDuration:    "PT10M",
	NumberOfTasks:   1,
	NumberOfRetries: 5,
	WorkerId:        "worker1",
	ScopeType:       "bpmn",
	URL:             "http://localhost:8090",
	PollingInterval: 10 * time.Second,
	Concurrency:     4,
	ShutdownTimeout: 30 * time.Second,
}
```

- Start the subscriber by passing the `SubscribeOptions` and your handler:

```
sub := flowable.SubscribeWithOptions(opts, worker.ExternalWorker)
```

`SubscribeWithOptions` returns immediately; the consumers run in the background
until you call `sub.Unsubscribe()`.

`LockDuration` and `NumberOfRetries` default to `PT5M` and `5` if left unset. Both
matter: the engine rejects an acquire with no lock duration, and asking for zero
retries is not a smaller request but no request — it returns nothing and reports
nothing, so a worker would simply look idle.

### Concurrency And Polling

`Concurrency` is the number of independent consumers. Each one polls the engine
and locks its own jobs, so no coordination between them is needed — the engine's
acquire-and-lock is what guarantees two consumers never get the same job. This is
also how you scale across several worker processes or machines.

Jobs within a single acquired batch are processed **sequentially** by the consumer
that acquired them. Raise `Concurrency` to process more jobs at the same time;
`NumberOfTasks` only controls how many jobs are fetched per round trip.

A consumer never polls while it still has work in hand: acquiring and processing
happen on the same goroutine. `PollingInterval` is the wait **only** when an
acquire returned no jobs — while jobs keep coming back, the consumer polls again
immediately, so a backlog is drained at full speed.

Be aware that the lock clock starts when a batch is acquired, not when each job in
it is reached. Keep `NumberOfTasks` × worst-case handler duration comfortably below
`LockDuration`, otherwise the tail of a batch can have its lock expire and be handed
to another worker while you are still processing it.

### Shutdown

`sub.Unsubscribe()` stops every consumer and waits for them to finish the job they
are currently processing, so results are reported rather than abandoned. It returns
an error if they do not finish within `ShutdownTimeout`, and is safe to call more
than once.

`Unsubscribe` spends its `ShutdownTimeout` finishing a batch a consumer already
holds rather than abandoning it. Whatever is left when the budget runs out stays
locked until `LockDuration` expires, and the engine then hands those jobs to
another worker.

`Stop` has no budget: consumers finish the job they are on and return, leaving the
rest of the batch locked. It also cancels a drain already under way, since whatever
made a caller stop mid-drain — the engine refusing to talk to it, say — is a reason
to put the batch down rather than keep working through it.

Consumers stop between jobs, never mid-job, so a result is always reported for a
job that was started.

An HTTP request already in flight is not cancelled either. A consumer waiting on an
unresponsive engine only returns once the HTTP client's timeout elapses, so the real
worst case for shutdown is the slowest handler **plus** that timeout.

Size `ShutdownTimeout` above both, and below any container grace period (for example
Kubernetes `terminationGracePeriodSeconds`, which defaults to 30s) so the process is
not killed mid-drain. Note the two package defaults are both 30s: if you keep the
default HTTP client and need `Unsubscribe` to report cleanly when the engine is
unreachable, either raise `ShutdownTimeout` or lower the client timeout with
`SetHTTPClient`.

### Error Reporting

The subscriber keeps running when it cannot acquire jobs or when the engine refuses
a job result. Set `OnError` to find out when that happens:

```
opts.OnError = func(sub *flowable.Subscription, e flowable.WorkerError) {
	log.Printf("worker problem: %s", e.Error())

	// A problem that will not clear on its own can stop the subscription.
	if e.Status == http.StatusUnauthorized {
		sub.Stop()
	}
}
```

The subscription is passed in rather than captured. `OnError` runs on a consumer's
goroutine, which may call back before the value `SubscribeWithOptions` returns has
been assigned, so capturing it would be a race.

**Use `sub.Stop()` here, never `sub.Unsubscribe()`.** `Unsubscribe` waits for every
consumer to finish, including the one running the callback, so it would stall until
`ShutdownTimeout` elapsed and then report a failure that had not happened. `Stop`
signals and returns immediately.

### Failing a job

Returning `HandlerFail` with only an `ErrorCode` leaves the job with no reason
attached: the engine ignores an error code on a failure, so whoever looks at the
job later sees an empty exception message. Give it the reason instead:

```go
return flowable.HandlerFail, &flowable.HandlerResult{
	ErrorMessage: "order service unreachable",
	ErrorDetails: "dial tcp: i/o timeout",
	Retries:      &retries,   // optional: how many attempts are left
	RetryTimeout: "PT5M",     // optional: how long before the next one
}
```

`ErrorCode` is for `HandlerBPMNError`, where it names the BPMN error to throw.

A result the engine will never accept is failed rather than left alone: a 400,
where it read the result and refused its content, or a failure before anything
was sent. Both repeat identically on every redelivery, so without that the lock
simply expires, the same job comes back, and that continues for ever without a
retry being used. Nothing else is failed — a 401, 403, 404 or 409 would be
refused for the same reason, and a 5xx or a request that did not complete may
have been applied already.

A refused result is the one worth watching, and `e.Unknown` says how to treat it:

- **`e.Unknown == false`** - the result was definitely not applied: it was never
  sent, or the engine answered 4xx, declining the request rather than failing on it.
  The job stays locked until `LockDuration` expires and is then handed to another
  worker, which will do the work a second time. `e.JobId` is there so you can
  record it.
- **`e.Unknown == true`** - the engine's handling of the result cannot be
  determined, either because the request did not complete or because the engine
  answered 5xx. A 5xx says it failed, not that it refused, and it may have failed
  after applying the result. Check the job's state before compensating; treating
  this as a rejection risks acting twice on work that in fact succeeded.

`OnError` should return quickly and must be safe for concurrent use. A panic inside
it is recovered and logged. Without it, these problems are only logged.

Note that the subscriber does not retry a refused result; it reports it and moves
on to the next job.

### Logging

Use `flowable.LoggingEnabled()` to read the flag and `flowable.SetEnableLogging()`
to change it. Reading or writing the exported `EnableLogging` variable directly
races with running consumers, which read it on every job.

### Noticing That A Subscription Has Stopped

`sub.Done()` returns a channel closed once every consumer has returned, which
happens after `Stop` or `Unsubscribe`. Wait on it alongside whatever else your
process waits for, so that a subscription stopping itself from `OnError` does not
leave the process alive with no workers:

```
select {
case <-stop: // SIGINT or SIGTERM
	if err := sub.Unsubscribe(); err != nil {
		log.Printf("unclean shutdown: %v", err)
		os.Exit(1)
	}
case <-sub.Done():
	log.Println("subscription stopped on its own; exiting so it can be restarted")
	os.Exit(1)
}
```

A process that is up but doing no work is harder to notice than one that exited:
health checks pass and nothing restarts it. Exiting non-zero hands that decision to
whatever supervises the process.

### HTTP Client

By default the package uses a client with a 30 second timeout and a connection pool
sized for up to 32 concurrent consumers. If you run a higher `Concurrency`, supply
your own client with `flowable.SetHTTPClient(...)`.

These settings, along with the credentials and headers, are **package-wide**
rather than per subscription. `URL` sits in `SubscribeOptions`, but the
credentials used against it do not, so a process talks to one engine as one
identity — which is what a worker normally is. Pointing two subscriptions at
different engines will not give them different credentials.

Call the `Set*` configuration functions before starting a subscription. They are
guarded internally, but assigning the exported package variables directly while
consumers are running is not safe.

### Logging

 - **Default:** logging is enabled by default.
 - **Control:** toggle logging at runtime from `main.go` using:

```
flowable.SetEnableLogging(true)  // enable (default)
flowable.SetEnableLogging(false) // disable
```

When logging is disabled the library will suppress internal `log.Printf` messages.

## Samples

```
package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/flowable/flowable-external-client-golang/flowable"
)

func ExternalWorker(status int, body string) (flowable.HandlerStatus, *flowable.HandlerResult) {

// Initialize return status

	res := &flowable.HandlerResult{
		Status:    flowable.HandlerSuccess,
		Variables: []flowable.HandlerVariable{},
		ErrorCode: "",
	}

	log.Printf("CustomWorker: processed job.")
	res.Status = flowable.HandlerSuccess
	return res.Status, res
}

func main() {

	flowable.SetAuth("admin", "test")
	opts := flowable.SubscribeOptions{
		Topic:           "testing",
		LockDuration:    "PT10M",
		NumberOfTasks:   1,
		NumberOfRetries: 5,
		WorkerId:        "worker1",
		ScopeType:       "bpmn",
		URL:             "http://localhost:8090",
		PollingInterval: 10 * time.Second,
		Concurrency:     4,
		ShutdownTimeout: 30 * time.Second,
	}

	sub := flowable.SubscribeWithOptions(opts, ExternalWorker)

	// Keep the application running until it is asked to stop
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	// Stop polling and let any job in progress finish before exiting
	log.Println("shutdown requested, finishing in-flight jobs...")
	if err := sub.Unsubscribe(); err != nil {
		log.Printf("unclean shutdown: %v", err)
		os.Exit(1)
	}
}
```

A more complete sample worker can be found in `worker/external_worker.go` and supports access to input parameters from the inbound _body_ variable. Handler results support _success_, _fail_, _bpmnError_ and _cmmnTerminate_ responses.

The _status_ parameter is the HTTP status of the acquire call that produced the job, so it is normally 2xx. An acquire that fails outright is logged and retried by the subscriber without invoking your handler.

### Writing A Handler

- **Handlers must be safe for concurrent use.** With `Concurrency` greater than 1 your handler is called from several goroutines at the same time. The sample worker keeps all of its state inside the call, which is the easiest way to stay safe; guard anything shared yourself.
- **Report failures by return value**, not by returning an error: use `HandlerFail`, `HandlerBPMNError` or `HandlerCMMNTerminate`. Returning a `nil` result with `HandlerSuccess` simply completes the job.
- **A panic will not take the worker down.** The library recovers from a panicking handler, fails that job and carries on with the next one.
- **Keep handlers shorter than the lock.** A job stays locked for `LockDuration` from the moment its batch was acquired, not from when your handler starts on it.



## Integration Tests With Cached HTTP Cassettes

Integration tests live in `test/integration/` and use a VCR-style recorder
(`go-vcr`). Recorded HTTP interactions are stored as cassettes in
`test/integration/cassettes`.

### Run from cache (no Flowable required)

This is the default. Existing cassettes are replayed and nothing touches the
network:

```bash
go test ./...
```

### Re-record cassettes

Requires a running Flowable instance. `VCR_RECORD=all` forces every interaction
to be recorded again, overwriting the cassettes:

```bash
VCR_RECORD=all go test ./test/integration/ -v
```

The base URL defaults to `http://localhost:8090/flowable-work`. If your engine is
served from a different path, set `FLOWABLE_URL`:

```bash
FLOWABLE_URL=http://localhost:8090 VCR_RECORD=all go test ./test/integration/ -v
```

Credentials are `admin`/`test`, set in `test/integration/helpers_test.go`.

> **Note:** cassettes are matched on method and URL, so they are tied to the base
> URL they were recorded against. Setting `FLOWABLE_URL` to a different host or
> context path *without* `VCR_RECORD=all` makes every cassette test fail with
> `requested interaction not found`. Either re-record, or leave `FLOWABLE_URL`
> unset when replaying.

### Live concurrency test

`TestConcurrencySmoke` in `test/integration/live_concurrency_test.go` does not use
cassettes — it runs several consumers against a real engine and checks that jobs
really are processed in parallel, that none is processed twice, and that
`Unsubscribe` drains cleanly. It is skipped unless `FLOWABLE_LIVE` is set:

```bash
FLOWABLE_LIVE=1 FLOWABLE_URL=http://localhost:8090 \
  go test ./test/integration/ -run TestConcurrencySmoke -v
```

It starts 12 process instances, subscribes with `Concurrency: 4` and a handler
that takes one second, and fails if the run takes as long as processing them one
after another would. The polling interval is deliberately set to 30 seconds: the
test only finishes quickly because a consumer polls again immediately while jobs
remain.

### Subscriber tests against a fake engine

`flowable/subscription_test.go` tests the subscriber itself without cassettes and
without a Flowable instance. `SubscribeOptions.URL` points anywhere and the client's
paths are fixed, so a stdlib `httptest.Server` serves as a fake engine: it can hand
out canned batches, drain to `[]`, and record exactly what each consumer sent.

```bash
go test -race ./flowable/ -v
```

Run these with `-race`. Some of what they cover, such as concurrent access to the
logging flag, only fails with the race detector enabled.

This is the right place for new subscriber tests. Cassettes cannot express the
behaviour that matters here: they have no notion of "and then empty forever", so
the drain-then-idle path cannot be modelled, and because the number and interleaving
of acquire calls varies between runs once several consumers are involved, a fixed
recording diverges on replay. A fake engine has neither problem, runs in
milliseconds, and asserts on what was sent rather than only on the engine state that
resulted.

Covered today:

- the worker id used to complete a job matches the one that acquired it
- the logging flag can be toggled while consumers are running

Worth adding: panic recovery leaving later jobs unaffected, stopping part-way
through a batch, `ShutdownTimeout` expiry, backoff when an acquire fails, and that
no acquire happens while a batch is being processed.

### Unit tests

`test/external_worker_test.go`, `test/getvar_test.go` and `test/variables_test.go`
cover the sample handler and the variable helpers. They need neither cassettes nor
an engine.
