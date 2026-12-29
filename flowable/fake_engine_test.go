package flowable_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeEngine stands in for Flowable so the subscriber can be tested without one.
//
// It hands out queued batches and records what came back, including the status
// it answered with: counting that a failure was attempted says nothing about
// whether the engine took it, and it is the engine taking it that uses up a
// retry.
type fakeEngine struct {
	mu sync.Mutex

	acquireStatus int
	resultStatus  int
	// statusByOperation overrides resultStatus per operation, e.g. refusing a
	// completion while still accepting the failure that follows.
	statusByOperation map[string]int

	queued   [][]map[string]interface{}
	requests []recordedRequest

	srv *httptest.Server
}

type recordedRequest struct {
	operation string
	body      map[string]interface{}
	status    int
}

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	e := &fakeEngine{
		acquireStatus:     200,
		resultStatus:      204,
		statusByOperation: map[string]int{},
	}
	e.srv = httptest.NewServer(http.HandlerFunc(e.handle))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *fakeEngine) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]interface{}
	_ = json.Unmarshal(raw, &body)

	if strings.HasSuffix(r.URL.Path, "/acquire/jobs") {
		e.mu.Lock()
		status := e.acquireStatus
		var batch []map[string]interface{}
		if status == 200 && len(e.queued) > 0 {
			batch, e.queued = e.queued[0], e.queued[1:]
		}
		e.requests = append(e.requests, recordedRequest{operation: "acquire", body: body, status: status})
		e.mu.Unlock()

		if status != 200 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"nope"}`))
			return
		}
		if batch == nil {
			batch = []map[string]interface{}{}
		}
		_ = json.NewEncoder(w).Encode(batch)
		return
	}

	parts := strings.Split(r.URL.Path, "/")
	operation := parts[len(parts)-1]

	e.mu.Lock()
	status, ok := e.statusByOperation[operation]
	if !ok {
		status = e.resultStatus
	}
	e.requests = append(e.requests, recordedRequest{operation: operation, body: body, status: status})
	e.mu.Unlock()

	w.WriteHeader(status)
	if status != 204 {
		_, _ = w.Write([]byte(`{"message":"refused"}`))
	}
}

// job is shaped like one a real engine returns.
func job(id string) map[string]interface{} {
	return map[string]interface{}{
		"id":                id,
		"processInstanceId": "PRC-" + id,
		"elementName":       "External Worker task",
		"retries":           3,
		"variables":         []interface{}{},
	}
}

// queueJobs hands out one job per acquire.
func (e *fakeEngine) queueJobs(ids ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range ids {
		e.queued = append(e.queued, []map[string]interface{}{job(id)})
	}
}

// queueBatch hands out every job in a single acquire.
func (e *fakeEngine) queueBatch(ids ...string) {
	batch := make([]map[string]interface{}, 0, len(ids))
	for _, id := range ids {
		batch = append(batch, job(id))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queued = append(e.queued, batch)
}

// attempted returns the requests made for one operation, whatever the answer.
func (e *fakeEngine) attempted(operation string) []recordedRequest {
	return e.matching(operation, false)
}

// accepted returns only those the engine answered with a 204.
func (e *fakeEngine) accepted(operation string) []recordedRequest {
	return e.matching(operation, true)
}

func (e *fakeEngine) matching(operation string, onlyAccepted bool) []recordedRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []recordedRequest
	for _, r := range e.requests {
		if r.operation == operation && (!onlyAccepted || r.status == 204) {
			out = append(out, r)
		}
	}
	return out
}

func (e *fakeEngine) url() string { return e.srv.URL }
