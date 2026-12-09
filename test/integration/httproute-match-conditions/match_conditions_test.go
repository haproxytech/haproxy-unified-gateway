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

package httproutematchconditions

import (
	"net/http"
	"path"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
)

// Test_MatchConditions programs a route whose rules carry header, method and
// query-param matches. All rules default to path prefix "/", so they all land
// in the same map entry and the golden value shows the conditional format
// with candidates ordered by the Gateway API precedence rules: method,
// header count, query count, then rule order, unconditional fallback last.
//
// A second route with a PCRE-only header regex is dropped from programming
// with a PartiallyInvalid condition, proving match validation reaches status.
// Both routes share the hostname, so the listener-route map also carries the
// comma-separated multi-candidate value exercised by lua.find_route.
func (s *MatchConditionsSuite) Test_MatchConditions() {
	fixtureDirPath := utils.GetCRDFixturePath()

	manifests := []string{
		"echo.yaml",
		"gateway.yaml",
		"gatewayclass.yaml",
		"route.yaml",
		"route-duplicate-unconditional.yaml",
		"route-invalid-regex.yaml",
	}
	s.CreateFixtures(fixtureDirPath, manifests)
	defer s.CleanupFixtures(fixtureDirPath, manifests)

	expectationsPath := path.Join(fixtureDirPath, "expectations")

	// The valid route is Accepted with all references resolved.
	s.ExpectRouteConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-match-conditions",
		s.YamlToRouteConditions(path.Join(expectationsPath, "route-conditions.yaml")))

	// The route with a PCRE-only header regex drops that rule and reports
	// PartiallyInvalid with the UnsupportedValue reason.
	s.ExpectRouteConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-invalid-regex",
		s.YamlToRouteConditions(path.Join(expectationsPath, "route-invalid-conditions.yaml")))

	// Two rules with identical unconditional matches must resolve to the
	// first rule's backend alone, not a random split between the two.
	s.ExpectRouteConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-dup-unconditional",
		s.YamlToRouteConditions(path.Join(expectationsPath, "route-dup-conditions.yaml")))

	// All three routes attach to the http listener.
	s.ExpectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "hug-gateway", "http", 3)

	// Map goldens: conditional path value + multi-candidate listener-route.
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents("hug_http_31081", expectedMapsPath)

	// Real requests: each conditional match reaches the echo backend, and the
	// unconditional catch-all still serves everything else.
	s.expectEcho("offload.haproxy", "/", "", "", http.Header{"Version": []string{"one"}}, http.StatusOK)
	s.expectEcho("offload.haproxy", "/", "", "",
		http.Header{"Version": []string{"two"}, "Color": []string{"blue"}}, http.StatusOK)
	s.expectEcho("offload.haproxy", "/", http.MethodPost, "", nil, http.StatusOK)
	s.expectEcho("offload.haproxy", "/", "", "animal=whale", nil, http.StatusOK)
	s.expectEcho("offload.haproxy", "/anything", "", "", nil, http.StatusOK)
}

// Test_RegexPath verifies how a RegularExpression path reaches the regex map.
//
// A valid alternation is wrapped in a group behind the route's own identity,
// so no alternative can match a request of another route. A regex with an
// alternative that does not start with "/" is dropped with a PartiallyInvalid
// condition and writes no map entry: unanchored, it would match every request
// of the listener, whatever the hostname.
func (s *MatchConditionsSuite) Test_RegexPath() {
	fixtureDirPath := utils.GetCRDFixturePath()

	manifests := []string{
		"echo.yaml",
		"gateway.yaml",
		"gatewayclass.yaml",
		"route-regex-path.yaml",
	}
	s.CreateFixtures(fixtureDirPath, manifests)
	defer s.CleanupFixtures(fixtureDirPath, manifests)

	expectationsPath := path.Join(fixtureDirPath, "expectations-regex-path")

	s.ExpectRouteConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-regex-path",
		s.YamlToRouteConditions(path.Join(expectationsPath, "route-conditions.yaml")))

	s.ExpectMapContents("hug_http_31081", path.Join(expectationsPath, "maps"))

	// The valid alternation serves both branches; the dropped alternative does
	// not become a catch-all.
	s.expectEcho("regex.haproxy", "/ok/a", "", "", nil, http.StatusOK)
	s.expectEcho("regex.haproxy", "/ok/b", "", "", nil, http.StatusOK)
	s.expectEcho("regex.haproxy", "/x", "", "", nil, http.StatusNotFound)
}

// Test_ConditionalRouteUpdateWithoutReload creates the listener and both its
// backends first, so adding the conditional route afterwards is a map-only
// edit: it must reach the data plane through the runtime API alone, with no
// reload. The delivery mechanism is the point -- a reload would mask a
// broken runtime push, because map files take the raw values the runtime
// command has to escape, so only the PID can tell them apart.
func (s *MatchConditionsSuite) Test_ConditionalRouteUpdateWithoutReload() {
	fixtureDirPath := utils.GetCRDFixturePath()

	// Phase 1: listener, backends and one unconditional route. Creating the
	// frontend and backends legitimately reloads; wait the reloads out.
	base := []string{
		"echo.yaml",
		"gateway.yaml",
		"gatewayclass.yaml",
		"route-duplicate-unconditional.yaml",
	}
	s.CreateFixtures(fixtureDirPath, base)
	defer s.CleanupFixtures(fixtureDirPath, base)

	// Phase 1's reloads are legitimate, but they only start once the controller
	// has processed the fixtures. The stability window must not be measured in
	// the idle gap before that: it would pass there and then hand back a PID the
	// phase-1 reload is about to replace, blaming phase 2 for it. Waiting for the
	// route to answer proves the programming landed first.
	s.expectEcho("dup.haproxy", "/", "", "", nil, http.StatusOK)

	oldPid := s.WaitForNoReloadsAnyMore(10*time.Second, 2*time.Second)

	// Phase 2: the conditional route alone. Same listener, same backends,
	// so nothing changes but map entries.
	route := []string{"route.yaml"}
	s.CreateFixtures(fixtureDirPath, route)
	defer s.CleanupFixtures(fixtureDirPath, route)

	// The route routes for real, conditions and all.
	s.expectEcho("offload.haproxy", "/", "", "", http.Header{"Version": []string{"one"}}, http.StatusOK)
	s.expectEcho("offload.haproxy", "/", http.MethodPost, "", nil, http.StatusOK)
	s.expectEcho("offload.haproxy", "/", "", "animal=whale", nil, http.StatusOK)

	// And it must have landed without a single reload.
	s.ConsistentlyNoReload(oldPid, 4*time.Second)
}
