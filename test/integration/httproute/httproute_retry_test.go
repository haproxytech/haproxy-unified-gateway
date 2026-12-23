// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httproute

import (
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
)

const (
	// Retry settings are part of the backend name hash.
	retryHash        = "1c94f19e22517d5996d19d15f297b8ea"
	retryUpdatedHash = "d10493ee152d3b8474930b341fc66bf6"
	retryBackend     = "hug_e2e-tests-httproute_http-echo_80_"
	mapFilePath      = "hug_http_8080"
	gatewayHTTPPort  = 8080 // template port, remapped through the suite PortMap
	requestTimeout   = 20 * time.Second
)

func (s *HTTPRouteTestSuite) Test_Retry_OK() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "retry", "retry_ok")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	expectationsPath := path.Join(fixturePath, "expectations")
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-retry",
		s.YamlToRouteConditions(path.Join(expectationsPath, "route-conditions.yaml")))
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)
	s.ExpectBackends(s.IntTest().Ctx, path.Join(expectationsPath, "backends"),
		[]string{retryBackend + retryHash})
	s.ExpectListenerRouteMapContents(path.Join(expectationsPath, "maps"))
	s.ExpectMapContents(mapFilePath, path.Join(expectationsPath, "maps"))
	s.startEchoBackends("http-echo")
	s.ExpectHTTPEcho(gatewayHTTPPort, "http-echo", routeHost, "/path1", http.StatusOK)
}

// Changing or removing the retry settings moves the rule to another backend.
func (s *HTTPRouteTestSuite) Test_Retry_Update_And_Removal() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "retry", "retry_ok")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-retry",
		s.YamlToRouteConditions(path.Join(fixturePath, "expectations", "route-conditions.yaml")))

	for _, step := range []struct {
		dir     string
		backend string
	}{
		{dir: "retry_update", backend: retryBackend + retryUpdatedHash},
		{dir: "retry_removal", backend: retryBackend + "_"},
	} {
		stepPath := path.Join(utils.GetCRDFixturePath(), "retry", step.dir)
		expectationsPath := path.Join(stepPath, "expectations")
		s.CreateFixtures(stepPath, []string{"route.yaml"})
		s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-retry",
			s.YamlToRouteConditions(path.Join(expectationsPath, "route-conditions.yaml")))
		s.ExpectBackends(s.IntTest().Ctx, path.Join(expectationsPath, "backends"), []string{step.backend})
		s.ExpectListenerRouteMapContents(path.Join(expectationsPath, "maps"))
		s.ExpectMapContents(mapFilePath, path.Join(expectationsPath, "maps"))
	}
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, retryBackend+retryHash)
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, retryBackend+retryUpdatedHash)
	s.startEchoBackends("http-echo")
	s.ExpectHTTPEcho(gatewayHTTPPort, "http-echo", routeHost, "/path1", http.StatusOK)
}

// An unsupported backoff rejects the route with UnsupportedValue.
func (s *HTTPRouteTestSuite) Test_Retry_Backoff_KO() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "retry", "backoff_ko")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-retry",
		s.YamlToRouteConditions(path.Join(fixturePath, "expectations", "route-conditions.yaml")))
	s.ExpectHTTPEcho(gatewayHTTPPort, "", routeHost, "/path1", http.StatusNotFound)
}

// Removing unsupported backoff must restore traffic without recreating the route.
func (s *HTTPRouteTestSuite) Test_Retry_Backoff_Transition() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "retry", "retry_ok")
	s.CreateFixtures(fixturePath, []string{"gatewayclass.yaml", "gateway.yaml", "http-echo.yaml"})
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})
	s.startEchoBackends("http-echo")

	for i, step := range []struct {
		dir        string
		wantStatus int
	}{
		{dir: "retry_ok", wantStatus: http.StatusOK},
		{dir: "backoff_ko", wantStatus: http.StatusNotFound},
		{dir: "retry_ok", wantStatus: http.StatusOK},
	} {
		stepPath := path.Join(utils.GetCRDFixturePath(), "retry", step.dir)
		s.CreateFixtures(stepPath, []string{"route.yaml"})
		conditions := s.YamlToRouteConditions(path.Join(stepPath, "expectations", "route-conditions.yaml"))
		conditions.SetGeneration(int64(i + 1))
		s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-retry", conditions)
		s.ExpectHTTPEcho(gatewayHTTPPort, "http-echo", routeHost, "/path1", step.wantStatus)
	}
}

// Test_Retry_Traffic checks that HAProxy retries a failing backend as the rule says.
func (s *HTTPRouteTestSuite) Test_Retry_Traffic() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "retry", "traffic")
	manifests := []string{"echo-service.yaml", "gateway.yaml", "gatewayclass.yaml", "route-traffic.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	backend := newFlakyServer()
	s.StartLocalBackend(httpclient.LocalBackendOpts{ServiceName: "http-echo", Handler: backend})
	// The retry rules are valid, so the route must be accepted.
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-retry-traffic",
		s.YamlToRouteConditions(path.Join(fixturePath, "expectations", "route-conditions.yaml")))

	for _, tc := range []struct {
		reqPath    string
		wantStatus int
		wantHits   int
	}{
		// attempts: 3 and codes: [503]: two failures are retried.
		{reqPath: "/retry/succeeds", wantStatus: http.StatusOK, wantHits: 3},
		// Every attempt fails: the client receives the last 503.
		{reqPath: "/retry/exhausts", wantStatus: http.StatusServiceUnavailable, wantHits: 4},
		// 504 is not a retry code: one attempt only.
		{reqPath: "/retry/other-code", wantStatus: http.StatusGatewayTimeout, wantHits: 1},
		// attempts: 0 disables retries.
		{reqPath: "/no-retry/once", wantStatus: http.StatusServiceUnavailable, wantHits: 1},
	} {
		status := s.retryStatus(tc.reqPath)
		if status != tc.wantStatus {
			s.T().Errorf("%s: status %d, want %d", tc.reqPath, status, tc.wantStatus)
		}
		if hits := backend.hitCount(tc.reqPath); hits != tc.wantHits {
			s.T().Errorf("%s: backend was asked %d times, want %d", tc.reqPath, hits, tc.wantHits)
		}
	}
}

// retryStatus waits until the path's backend is ready, then requests the path once.
func (s *HTTPRouteTestSuite) retryStatus(reqPath string) int {
	client := s.NewHTTPClient(gatewayHTTPPort, httpclient.WithTimeout(requestTimeout))
	// Each rule owns a backend, so the probe stays under the measured path.
	ready := utils.WaitFor(s.IntTest().Ctx, time.Second, requestTimeout, func() bool {
		return client.Get(routeHost, path.Join(path.Dir(reqPath), "ready"), nil).Status == http.StatusOK
	})
	if !ready {
		s.T().Fatalf("%s: its backend did not become ready within %s", reqPath, requestTimeout)
	}
	s.RecordRequest()
	return client.Get(routeHost, reqPath, nil).Status
}

// flakyServer fails each tracked path a fixed number of times.
type flakyServer struct {
	mu       sync.Mutex
	failures map[string]int
	hits     map[string]int
	codes    map[string]int
}

// failureCode is the status of a failing path with no code of its own.
const failureCode = http.StatusServiceUnavailable

// newFlakyServer returns the failure plan of the retry traffic test.
func newFlakyServer() *flakyServer {
	return &flakyServer{
		// A negative count never recovers.
		failures: map[string]int{
			"/retry/succeeds":   2,
			"/retry/exhausts":   -1,
			"/retry/other-code": -1,
			"/no-retry/once":    1,
		},
		hits: map[string]int{},
		// Every other failing path answers 503.
		codes: map[string]int{"/retry/other-code": http.StatusGatewayTimeout},
	}
}

func (f *flakyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits[r.URL.Path]++
	failures, tracked := f.failures[r.URL.Path]
	if tracked && failures != 0 {
		if failures > 0 {
			f.failures[r.URL.Path] = failures - 1
		}
		code, ok := f.codes[r.URL.Path]
		if !ok {
			code = failureCode
		}
		w.WriteHeader(code)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// A failing path answers its own status, or 503 when it has none.
func TestFlakyServerFailureStatus(t *testing.T) {
	f := newFlakyServer()
	get := func(reqPath string) int {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, reqPath, nil))
		return rec.Code
	}

	for _, tc := range []struct {
		reqPath string
		want    []int
		hits    int
	}{
		{reqPath: "/retry/succeeds", want: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusOK}, hits: 3},
		{reqPath: "/retry/exhausts", want: []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}, hits: 2},
		{reqPath: "/retry/other-code", want: []int{http.StatusGatewayTimeout}, hits: 1},
		{reqPath: "/no-retry/once", want: []int{http.StatusServiceUnavailable, http.StatusOK}, hits: 2},
		{reqPath: "/retry/ready", want: []int{http.StatusOK}, hits: 1},
	} {
		for i, want := range tc.want {
			if got := get(tc.reqPath); got != want {
				t.Errorf("%s request %d: status %d, want %d", tc.reqPath, i+1, got, want)
			}
		}
		if got := f.hitCount(tc.reqPath); got != tc.hits {
			t.Errorf("%s: hit count %d, want %d", tc.reqPath, got, tc.hits)
		}
	}
}

func (f *flakyServer) hitCount(reqPath string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[reqPath]
}
