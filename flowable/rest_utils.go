package flowable

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"time"
)

// rest_utils.go centralizes HTTP helpers, default headers, and auth settings used by the package.

const (
	// DefaultHTTPTimeout bounds every REST call. Without a timeout a single
	// unresponsive connection parks a consumer indefinitely and Unsubscribe can
	// never complete.
	DefaultHTTPTimeout = 30 * time.Second

	// defaultMaxIdleConnsPerHost keeps enough connections in the pool for a
	// reasonably concurrent subscription. The net/http default of 2 would make
	// most requests redial once several consumers are running. Use
	// SetHTTPClient if you need a higher concurrency than this.
	defaultMaxIdleConnsPerHost = 32
)

// configMu guards the package-level configuration below. Consumers read it on
// every request, so a Set* call made while a subscription is running would
// otherwise be a data race.
var configMu sync.RWMutex

// Package-level auth, header, and HTTP client configuration.
// Prefer the Set* functions over assigning these directly; direct assignment
// bypasses configMu and is only safe before a subscription is started.
var (
	AuthUser       = ""
	AuthPass       = ""
	BearerToken    = ""
	DefaultHeaders = map[string]string{
		"Accept":       "application/json",
		"Content-Type": "application/json",
	}
	HTTPClient *http.Client = NewDefaultHTTPClient()
)

// NewDefaultHTTPClient returns the HTTP client used by the package by default:
// a bounded timeout and a connection pool sized for concurrent consumers.
func NewDefaultHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	transport.MaxIdleConns = defaultMaxIdleConnsPerHost * 4
	return &http.Client{
		Timeout:   DefaultHTTPTimeout,
		Transport: transport,
	}
}

// SetHTTPClient allows callers to override the HTTP client used for REST requests.
// This is useful for injecting a VCR recorder transport for testing.
func SetHTTPClient(c *http.Client) {
	configMu.Lock()
	defer configMu.Unlock()
	HTTPClient = c
}

// httpClient returns the configured client for a single request.
func httpClient() *http.Client {
	configMu.RLock()
	defer configMu.RUnlock()
	if HTTPClient == nil {
		return http.DefaultClient
	}
	return HTTPClient
}

// SetAuth allows callers to override the basic auth credentials used for REST requests.
func SetAuth(user, pass string) {
	configMu.Lock()
	defer configMu.Unlock()
	AuthUser = user
	AuthPass = pass
}

// SetBearerToken allows callers to set a Bearer token for REST requests.
func SetBearerToken(token string) {
	configMu.Lock()
	defer configMu.Unlock()
	BearerToken = token
}

// SetDefaultHeader sets or overrides a default header key/value for REST requests.
func SetDefaultHeader(key, value string) {
	configMu.Lock()
	defer configMu.Unlock()
	DefaultHeaders[key] = value
}

// prepareRequest applies default headers and authentication to an http.Request
func prepareRequest(req *http.Request) {
	configMu.RLock()
	defer configMu.RUnlock()
	for k, v := range DefaultHeaders {
		req.Header.Set(k, v)
	}
	if AuthUser != "" || AuthPass != "" {
		req.SetBasicAuth(AuthUser, AuthPass)
	}
	// set bearer token if available (won't exist on *http.Request)
	if BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+BearerToken)
	}
}

// restGet performs a GET request to the provided full URL and returns status, body bytes, and error.
func restGet(fullURL string) (status int, body []byte, err error) {
	req, err := http.NewRequest("GET", fullURL, nil)
	if err != nil {
		return -1, nil, err
	}

	prepareRequest(req)

	resp, err := httpClient().Do(req)
	if err != nil {
		return -1, nil, err
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, bodyBytes, nil
}

// restPost performs a POST request to the provided full URL with the given JSON payload.
func restPost(fullURL string, payload []byte) (status int, body []byte, err error) {
	req, err := http.NewRequest("POST", fullURL, bytes.NewReader(payload))
	if err != nil {
		return -1, nil, err
	}

	prepareRequest(req)

	resp, err := httpClient().Do(req)
	if err != nil {
		return -1, nil, err
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, bodyBytes, nil
}
