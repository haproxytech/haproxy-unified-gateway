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

package httprouteisolation

import (
	"path"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
)

// Adding HTTPRouteIsolationTestSuite, just to be able to debug directly
type HTTPRouteIsolationTestSuite struct {
	HTTPRouteIsolationSuite
}

func TestHTTPRouteIsolationTestSuite(t *testing.T) {
	suite.Run(t, new(HTTPRouteIsolationTestSuite))
}

func (s *HTTPRouteIsolationTestSuite) Test_HTTPRoute_ListenerIsolation_1_route_attaches_to_empty_hostname() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "1-route-attaches-to-empty-hostname")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-attaches-to-empty-hostname"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// The empty-hostname listener serves any host; a route on another listener is
	// not reachable through a host that listener would own.
	s.expectEcho("http-echo", "anything.test", "/empty-hostname")
	s.expectNotFound("abc.foo.example.com", "/wildcard-example-com")
}

func (s *HTTPRouteIsolationTestSuite) Test_HTTPRoute_ListenerIsolation_2_route_attaches_to_wildcard_example_com() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "2-route-attaches-to-wildcard-example-com")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-attaches-to-wildcard-example-com"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// Only *.example.com (one level) is served by this listener; the deeper
	// wildcard and the exact listener have no route.
	s.expectEcho("http-echo", "x.example.com", "/wildcard-example-com")
	s.expectNotFound("x.foo.example.com", "/wildcard-example-com")
	s.expectNotFound("abc.foo.example.com", "/wildcard-example-com")
}

func (s *HTTPRouteIsolationTestSuite) Test_HTTPRoute_ListenerIsolation_3_route_attaches_to_wildcard_foo_example_com() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "3-route-attaches-to-wildcard-foo-example-com")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-attaches-to-wildcard-foo-example-com"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// The *.foo.example.com listener serves its own subdomain; the shallower
	// wildcard and the exact listener have no route.
	s.expectEcho("http-echo", "x.foo.example.com", "/wildcard-foo-example-com")
	s.expectNotFound("x.example.com", "/wildcard-foo-example-com")
	s.expectNotFound("abc.foo.example.com", "/wildcard-foo-example-com")
}

func (s *HTTPRouteIsolationTestSuite) Test_HTTPRoute_ListenerIsolation_4_route_attaches_to_abc_foo_example_com() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "4-route-attaches-to-abc-foo-example-com")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "route-conditions.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	httpRouteName := "route-attaches-to-abc-foo-example-com"
	s.expectConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, httpRouteName, expectedConditions)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// The exact listener serves only its own host; the wildcard listener has no route.
	s.expectEcho("http-echo", "abc.foo.example.com", "/abc-foo-example-com")
	s.expectNotFound("x.foo.example.com", "/abc-foo-example-com")
}

func (s *HTTPRouteIsolationTestSuite) Test_HTTPRoute_ListenerIsolation_5_all() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "5-all")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_http_8080"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Check Maps
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// Each route is reachable through its own listener and host.
	s.expectEcho("http-echo", "anything.test", "/empty-hostname")
	s.expectEcho("http-echo", "x.example.com", "/wildcard-example-com")
	s.expectEcho("http-echo", "x.foo.example.com", "/wildcard-foo-example-com")
	s.expectEcho("http-echo", "abc.foo.example.com", "/abc-foo-example-com")
}
