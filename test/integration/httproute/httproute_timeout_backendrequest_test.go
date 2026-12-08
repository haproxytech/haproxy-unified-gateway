//
// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httproute

import (
	"net/http"
	"path"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
)

// slowResponse is longer than the smallest backendRequest in the fixtures, so
// it is cut by the configured timeout rather than answered.
const slowResponse = 12 * time.Second

func (s *HTTPRouteTestSuite) Test_Timeout_OK() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "timeout"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, "backendrequest_ok")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{"hug_e2e-tests-httproute_http-echo_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	// For FE http
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// The backend answers after longer than the 10s backendRequest, so HAProxy
	// must give up with a 504 rather than wait for it. It starts after the
	// static expectation, which compares the config without server entries.
	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		Handler:     httpclient.Delay(slowResponse, httpclient.Echo("http-echo")),
	})
	s.ExpectHTTP(s.NewHTTPClient(8080, httpclient.WithTimeout(30*time.Second)),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/path1"},
		httpclient.Expectation{Status: http.StatusGatewayTimeout})
}

func (s *HTTPRouteTestSuite) Test_Timeout_Update() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "timeout"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, "backendrequest_ok")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{"hug_e2e-tests-httproute_http-echo_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	// For FE http
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	fixturePath = path.Join(fixtureDirPath, fixtureDir, "backendrequest_update")
	expectationsPath = path.Join(fixturePath, "expectations")
	backendsExpectationsPath = path.Join(expectationsPath, "backends")
	expectedBackends = []string{"hug_e2e-tests-httproute_http-echo_80__"}
	s.CreateFixtures(fixturePath, []string{"route.yaml"})
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Both static expectations ran before the backend existed. With the 20s
	// backendRequest, the slow backend now answers before the timeout.
	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		Handler:     httpclient.Delay(slowResponse, httpclient.Echo("http-echo")),
	})
	want := echoFromAny(routeHost, "/path1", "http-echo")
	s.ExpectHTTP(s.NewHTTPClient(8080, httpclient.WithTimeout(30*time.Second)),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/path1"}, want)
}

func (s *HTTPRouteTestSuite) Test_Timeout_Removal() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "timeout"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, "backendrequest_ok")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{"hug_e2e-tests-httproute_http-echo_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	// For FE http
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	fixturePath = path.Join(fixtureDirPath, fixtureDir, "backendrequest_removal")
	expectationsPath = path.Join(fixturePath, "expectations")
	backendsExpectationsPath = path.Join(expectationsPath, "backends")
	expectedBackends = []string{"hug_e2e-tests-httproute_http-echo_80__"}
	s.CreateFixtures(fixturePath, []string{"route.yaml"})
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Dropping the timeout leaves the route served. The backend starts after
	// the static expectation, which compares the config without server entries.
	s.startEchoBackends("http-echo")
	s.ExpectHTTPEcho(8080, "http-echo", routeHost, "/path1", http.StatusOK)
}
