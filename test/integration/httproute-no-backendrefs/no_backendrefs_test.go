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

package httproutenobackendrefs

import (
	"net/http"
	"path"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
)

const (
	routeHost         = "nobe.haproxy"
	gatewayHTTPPort   = 31081 // template port, remapped through the suite PortMap
	echoEndpointSlice = "http-echo"
	echoResponseBody  = "echo-backend"
)

// Test_NoBackendRefsRules drives real HTTP requests through HAProxy to prove
// that rules without backendRefs terminate on the controller's status-code
// backend (404 by default, 500 in Gateway API compatibility mode) instead of
// falling through to a valid catchall rule, while redirect filters and the
// catchall itself keep working.
func (s *NoBackendRefsSuite) Test_NoBackendRefsRules() {
	fixtureDirPath := utils.GetCRDFixturePath()

	manifests := []string{
		"echo-service.yaml",
		"gateway.yaml",
		"gatewayclass.yaml",
		"route-no-backendrefs.yaml",
	}
	s.CreateFixtures(fixtureDirPath, manifests)
	defer s.CleanupFixtures(fixtureDirPath, manifests)

	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: echoEndpointSlice,
		Handler:     httpclient.Static(http.StatusOK, nil, echoResponseBody),
	})
	client := s.NewHTTPClient(gatewayHTTPPort)

	// The route programs fully: backendless rules do not degrade its status.
	expectationsPath := path.Join(fixtureDirPath, "expectations")
	s.ExpectRouteConditionsUpdated(s.IntTest().Ctx, s.IntTest().Namespace, "route-no-backendrefs",
		s.YamlToRouteConditions(path.Join(expectationsPath, "route-conditions.yaml")))
	s.ExpectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "hug-gateway", "http", 1)

	pseudoStatus := http.StatusNotFound
	if s.gwapiCompat {
		pseudoStatus = http.StatusInternalServerError
	}

	// Omitted and explicit empty backendRefs win over the valid catchall.
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/nil-refs"},
		httpclient.Expectation{Status: pseudoStatus})
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/empty-refs"},
		httpclient.Expectation{Status: pseudoStatus})

	// A backendless prefix rule terminates its whole subtree, no fallthrough.
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/blocked-refs"},
		httpclient.Expectation{Status: pseudoStatus})
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/blocked-refs/deeper"},
		httpclient.Expectation{Status: pseudoStatus})

	// A redirect filter on a backendless rule still redirects.
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/redirect-refs"},
		httpclient.Expectation{
			Status: http.StatusFound,
			Header: map[string]string{"Location": "https://example.com/redirect-refs"},
		})

	// The conditional backendless candidate shares the catchall entry: the
	// header selects the status-code backend, its absence falls back to echo.
	backendlessHeader := http.Header{"X-Backend": []string{"none"}}
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/cond", Header: backendlessHeader},
		httpclient.Expectation{Status: pseudoStatus})
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/cond"},
		httpclient.Expectation{Status: http.StatusOK, Body: echoResponseBody})

	// The valid catchall still serves everything else.
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: routeHost, Path: "/catchall"},
		httpclient.Expectation{Status: http.StatusOK, Body: echoResponseBody})

	// A host with no route at all stays 404, in compatibility mode too.
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: "unknown.haproxy", Path: "/nil-refs"},
		httpclient.Expectation{Status: http.StatusNotFound})
}
