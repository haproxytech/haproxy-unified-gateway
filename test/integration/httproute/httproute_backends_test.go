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
	"strings"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route")
	manifests := []string{"gateway.yaml", "gatewayclass.yaml", "http-echo-1.yaml", "http-echo-2.yaml", "http-echo-3.yaml", "route-1.yaml"}
	mapFileRelativePath := "hug_http_8080"
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, manifests, []string{mapFileRelativePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{"hug_e2e-tests-httproute_http-echo-1_80__", "hug_e2e-tests-httproute_http-echo-2_80__", "hug_e2e-tests-httproute_http-echo-3_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	// /route1 is weighted between the two backends, so either answers; /route3
	// has its own backend, and a path no rule matches is not routed at all.
	// The backends start after the static expectations, which compare the
	// config without its (now dynamic) server entries.
	s.startEchoBackends("http-echo-1", "http-echo-2", "http-echo-3")
	s.ExpectHTTP(s.NewHTTPClient(8080),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route1"},
		echoFromAny(routeHost, "/route1", "http-echo-1", "http-echo-2"))
	s.ExpectHTTPEcho(8080, "http-echo-3", routeHost, "/route3", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/route2", http.StatusNotFound)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_filter() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	mapFileRelativePath := "hug_http_8080"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_filter")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFileRelativePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{
		"hug_e2e-tests-httproute_http-echo-1_80__",
		"hug_e2e-tests-httproute_http-echo-2_80_e771b6a447417b25dc95464a26a6cc87",
		"hug_e2e-tests-httproute_http-echo-3_80__",
	}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	s.startEchoBackends("http-echo-1", "http-echo-2", "http-echo-3")
	s.ExpectHTTP(s.NewHTTPClient(8080),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route1"},
		echoFromAny(routeHost, "/route1", "http-echo-1", "http-echo-2"))
	s.ExpectHTTPEcho(8080, "http-echo-3", routeHost, "/route3", http.StatusOK)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_response_header_filter() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	mapFileRelativePath := "hug_http_8080"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_response_header_filter")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFileRelativePath})

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{
		"hug_e2e-tests-httproute_http-echo-1_80_94509efedc7f21eaa984f3a51d5d6edc",
	}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	s.startEchoBackends("http-echo-1")
	want := echoFromAny(routeHost, "/route1", "http-echo-1")
	want.Header = map[string]string{"X-Custom-Response": "hello"}
	s.ExpectHTTP(s.NewHTTPClient(8080),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route1"}, want)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_url_rewrite() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	mapFileRelativePath := "hug_http_8080"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_url_rewrite")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFileRelativePath})

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{
		"hug_e2e-tests-httproute_http-echo-1_80_dabac5b6954afe29685ddd2d2e164b96",
	}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	// The request matches /route1 but reaches the backend with the rewritten
	// path, which is what the echo reports back.
	s.startEchoBackends("http-echo-1")
	s.ExpectHTTP(s.NewHTTPClient(8080),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route1"},
		echoFromAny(routeHost, "/new-path", "http-echo-1"))
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_redirect() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	mapFileRelativePath := "hug_http_8080"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_redirect")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFileRelativePath})

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{
		"hug_redirect_0a19443037896884091efc4f20923e4d",
		"hug_redirect_9769de3253e6068ceb3c78cf92e3305c",
	}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	httpClient := s.NewHTTPClient(8080)
	s.ExpectHTTP(httpClient,
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route1"},
		httpclient.Expectation{Status: http.StatusMovedPermanently, Check: func(r httpclient.Response) bool {
			location := r.Header.Get("Location")
			return strings.HasPrefix(location, "https://example.haproxy") &&
				strings.HasSuffix(location, "/route1")
		}})
	s.ExpectHTTP(httpClient,
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route2"},
		httpclient.Expectation{Status: http.StatusMovedPermanently, Check: func(r httpclient.Response) bool {
			location := r.Header.Get("Location")
			return strings.Contains(location, "//example.org") &&
				strings.HasSuffix(location, "/route2")
		}})
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_cors() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	mapFileRelativePath := "hug_http_8080"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_cors")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFileRelativePath})

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{
		"hug_e2e-tests-httproute_http-echo-1_80_c6af167c07cbe29398c410dae94f5dd9",
	}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	s.startEchoBackends("http-echo-1")
	origin := "http://example.haproxy"
	httpClient := s.NewHTTPClient(8080)
	s.ExpectHTTP(httpClient,
		httpclient.Request{Method: http.MethodOptions, Host: routeHost, Path: "/route1", Header: http.Header{
			"Origin":                        {origin},
			"Access-Control-Request-Method": {"GET"},
		}},
		httpclient.Expectation{Status: http.StatusNoContent, Header: map[string]string{
			"Access-Control-Allow-Origin":   origin,
			"Access-Control-Allow-Methods":  "GET, POST",
			"Access-Control-Allow-Headers":  "Content-Type, Authorization",
			"Access-Control-Expose-Headers": "X-Request-Id",
			"Access-Control-Max-Age":        "3600",
		}})
	want := echoFromAny(routeHost, "/route1", "http-echo-1")
	want.Header = map[string]string{
		"Access-Control-Allow-Origin":   origin,
		"Access-Control-Expose-Headers": "X-Request-Id",
	}
	s.ExpectHTTP(httpClient,
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/route1", Header: http.Header{
			"Origin": {origin},
		}}, want)
}

// Not implement
// func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_filter_ko_mirror() {
// 	fixtureDirPath := utils.GetCRDFixturePath()
// 	fixtureDir := "backends"
// 	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_filter_ko_mirror")
// 	s.CreateFixtures(fixturePath, nil)
// 	defer s.CleanupFixtures(fixturePath, nil)

// 	expectationsPath := path.Join(fixturePath, "expectations")
// 	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
// 	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

// 	httpRouteName := "route-echo-1"
// 	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)
// }

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_filter_ko_cross_level() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_filter_ko_cross_level")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// The rule mixes a rule-level and a backendRef-level filter, so the whole
	// route is rejected and nothing is routed.
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/route1", http.StatusNotFound)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_filter_ko_partial() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_filter_ko_partial")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)
	s.startEchoBackends("http-echo-1")

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Only the invalid rule is dropped: /valid is served, /invalid is not.
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/valid", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/invalid", http.StatusNotFound)
}

// A filter value that would add lines to the shared configuration drops its
// rule. The other rule of the route is still served.
func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_filter_ko_unsafe_value() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_filter_ko_unsafe_value")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)
	s.startEchoBackends("http-echo-1")

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// The configuration is written after the status: wait for the valid rule.
	var literal []string
	var unsafeRendered bool
	s.Eventually(func() bool {
		backends, err := s.IntTest().HaproxyClient.BackendsGet()
		if err != nil {
			return false
		}
		literal, unsafeRendered = nil, false
		for _, backend := range backends {
			for _, rule := range backend.HTTPRequestRuleList {
				if rule.Type == "del-header" {
					unsafeRendered = true
				}
				if rule.HdrName == "X-Literal" {
					literal = append(literal, rule.HdrFormat)
				}
			}
		}
		return len(literal) > 0
	}, 30*time.Second, 200*time.Millisecond)
	s.False(unsafeRendered, "the unsafe rule must not be rendered")
	s.Equal([]string{`'%%[env(HOME)] is not evaluated'`}, literal)

	// The valid rule reaches the backend, and its header is a literal: the
	// sample expression was escaped, not expanded.
	want := echoFromAny(routeHost, "/valid", "http-echo-1")
	want.Check = func(r httpclient.Response) bool {
		var got httpclient.EchoResponse
		return r.JSON(&got) == nil &&
			got.Backend == "http-echo-1" &&
			http.Header(got.Headers).Get("X-Literal") == "%[env(HOME)] is not evaluated"
	}
	s.ExpectHTTP(s.NewHTTPClient(8080),
		httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/valid"}, want)
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/invalid", http.StatusNotFound)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_filter_ko_all_rules_invalid() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_filter_ko_all_rules_invalid")
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Every rule is invalid, so nothing of the route is served.
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/route1", http.StatusNotFound)
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/route2", http.StatusNotFound)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_dynamic_delete_1_backend() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"
	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route")
	manifests := []string{"gateway.yaml", "gatewayclass.yaml", "http-echo-1.yaml", "http-echo-2.yaml", "http-echo-3.yaml", "route-1.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	mapFileRelativePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, manifests, []string{mapFileRelativePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{"hug_e2e-tests-httproute_http-echo-1_80__", "hug_e2e-tests-httproute_http-echo-2_80__", "hug_e2e-tests-httproute_http-echo-3_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	// - name: http-echo-2
	//   port: 80
	//   weight: 90
	// from route-1
	// Backend hug_e2e-tests-httproute_http-echo-2_80__ should be deleted
	manifests = []string{"route-1-v2.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	backendsExpectationsPath = path.Join(backendsExpectationsPath, "v2")
	expectedBackends = []string{"hug_e2e-tests-httproute_http-echo-1_80__", "hug_e2e-tests-httproute_http-echo-3_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, "hug_e2e-tests-httproute_http-echo-2_80__")

	// Check Maps
	expectedMapsPath = path.Join(expectedMapsPath, "v2")
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	// http-echo-2 is gone from the route, so /route1 now always reaches
	// http-echo-1, and the untouched /route3 still reaches http-echo-3. The
	// backends start after the static expectations, which compare the config
	// without its (now dynamic) server entries.
	s.startEchoBackends("http-echo-1", "http-echo-3")
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/route1", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo-3", routeHost, "/route3", http.StatusOK)
}

func (s *HTTPRouteTestSuite) Test_HTTPRoute_Backend_1_route_1_backend_dynamic_delete_service() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "backends"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, "1_route_1_backend")
	manifests := []string{"gateway.yaml", "gatewayclass.yaml", "http-echo-1.yaml", "route-1.yaml"}
	mapFileRelativePath := "hug_http_8080"
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixturesCheckMapFiles(fixturePath, manifests, []string{mapFileRelativePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-echo-1"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "gateway", "http", 1)

	// haproxy.cfg Backends
	backendsExpectationsPath := path.Join(expectationsPath, "backends")
	expectedBackends := []string{"hug_e2e-tests-httproute_http-echo-1_80__"}
	s.ExpectBackends(s.IntTest().Ctx, backendsExpectationsPath, expectedBackends)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	// While the Service exists, the route reaches its backend. The backend
	// starts after the static expectation, which compares the config without
	// its (now dynamic) server entries.
	s.startEchoBackends("http-echo-1")
	s.ExpectHTTPEcho(8080, "http-echo-1", routeHost, "/route1", http.StatusOK)

	// Now remove the Service http-echo-1
	// Backend hug_e2e-tests-httproute_http-echo-1_80__ should be deleted
	s.deleteService("http-echo-1")
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, "hug_e2e-tests-httproute_http-echo-1_80__")
	s.CreateFixtures(fixturePath, []string{"http-echo-1.yaml"}) // Recreate the service in order to please the defer  s.CleanupFixtures(fixturePath, manifests)
}

func (s *HTTPRouteTestSuite) deleteService(name string) *v1.Service {
	var service v1.Service
	err := s.IntTest().Client.Get(s.IntTest().Ctx, client.ObjectKey{Name: name, Namespace: s.IntTest().Namespace}, &service)
	s.Require().NoError(err)

	err = s.IntTest().Client.Delete(s.IntTest().Ctx, &service)
	s.Require().NoError(err)

	return &service
}
