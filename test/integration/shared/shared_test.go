// Copyright 2026 HAProxy Technologies LLC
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

package shared

import (
	"net/http"
	"path"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	templateUnsupportedPort = 9090

	dirTwoGateways     = "manifests/1-two-gateways-same-port"
	dirHostnameMerge   = "manifests/2-hostname-merge"
	dirPrefix          = "manifests/3-prefix-precedence"
	dirConditional     = "manifests/4-conditional"
	dirConflict        = "manifests/5-protocol-conflict"
	dirUnsupported     = "manifests/6-unsupported"
	dirListenerSet     = "manifests/7-listenerset"
	dirTLSSNI          = "manifests/8-tls-sni"
	dirConcurrent      = "manifests/9-concurrent"
	dirServerRemoval   = "manifests/11-server-removal"
	dirWeight          = "manifests/12-weight"
	dirBackendlessRule = "manifests/10-backendless-rule"
	dirTLSCertificate  = "manifests/tls-cert"
)

// TestMultipleGatewaysSamePortMerged deploys two Gateways from different
// namespaces with listeners on the same port at once. Their listeners are
// merged into one frontend and both sets of routes are served.
func (s *SharedSuite) TestMultipleGatewaysSamePortMerged() {
	s.startEcho(nsAlpha, "echo-alpha", "echo-alpha")
	s.startEcho(nsBeta, "echo-beta", "echo-beta")

	s.applyFixtures(
		fixtureApply{Namespace: nsAlpha, Path: dirTwoGateways, Names: []string{"gateway-alpha.yaml", "route-alpha.yaml"}},
		fixtureApply{Namespace: nsBeta, Path: dirTwoGateways, Names: []string{"gateway-beta.yaml", "route-beta.yaml"}},
	)
	defer s.CleanupFixturesInNamespace(dirTwoGateways, nsAlpha, []string{"gateway-alpha.yaml", "route-alpha.yaml"})
	defer s.CleanupFixturesInNamespace(dirTwoGateways, nsBeta, []string{"gateway-beta.yaml", "route-beta.yaml"})

	s.ExpectHTTPEcho(templateHTTPPort, "echo-alpha", "alpha.example", "/alpha", 200)
	s.ExpectHTTPEcho(templateHTTPPort, "echo-beta", "beta.example", "/beta", 200)

	s.expectListenerCondition(nsAlpha, "gateway-alpha", "http",
		gatewayv1.ListenerConditionProgrammed, metav1.ConditionTrue, gatewayv1.ListenerReasonProgrammed)
	s.expectListenerCondition(nsBeta, "gateway-beta", "http",
		gatewayv1.ListenerConditionProgrammed, metav1.ConditionTrue, gatewayv1.ListenerReasonProgrammed)

	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-alpha"), 1)
	s.ExpectBackendServerStates(backendName(nsBeta, "echo-beta"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirTwoGateways, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestHostnameMergeAcrossGateways merges an exact-hostname listener and a
// wildcard one on the same port and tells them apart by Host.
func (s *SharedSuite) TestHostnameMergeAcrossGateways() {
	s.startEcho(nsAlpha, "echo-alpha", "echo-alpha")
	s.startEcho(nsBeta, "echo-beta", "echo-beta")

	s.applyFixtures(
		fixtureApply{Namespace: nsAlpha, Path: dirHostnameMerge, Names: []string{"gateway-alpha.yaml", "route-alpha.yaml"}},
		fixtureApply{Namespace: nsBeta, Path: dirHostnameMerge, Names: []string{"gateway-beta.yaml", "route-beta.yaml"}},
	)
	defer s.CleanupFixturesInNamespace(dirHostnameMerge, nsAlpha, []string{"gateway-alpha.yaml", "route-alpha.yaml"})
	defer s.CleanupFixturesInNamespace(dirHostnameMerge, nsBeta, []string{"gateway-beta.yaml", "route-beta.yaml"})

	s.ExpectHTTPEcho(templateHTTPPort, "echo-alpha", "api.example", "/exact", 200)
	s.ExpectHTTPEcho(templateHTTPPort, "echo-beta", "app.example", "/wildcard", 200)

	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-alpha"), 1)
	s.ExpectBackendServerStates(backendName(nsBeta, "echo-beta"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirHostnameMerge, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestPrefixPrecedence keeps the longest prefix of one route winning while a
// second rule serves the rest.
func (s *SharedSuite) TestPrefixPrecedence() {
	s.startEcho(nsGamma, "echo-static", "echo-static")
	s.startEcho(nsGamma, "echo-app", "echo-app")

	s.CreateFixturesInNamespace(dirPrefix, nsGamma, nil)
	defer s.CleanupFixturesInNamespace(dirPrefix, nsGamma, nil)

	s.ExpectHTTPEcho(templateHTTPPort, "echo-static", "prefix.example", "/app/static/main.js", 200)
	s.ExpectHTTPEcho(templateHTTPPort, "echo-app", "prefix.example", "/app/main.js", 200)

	s.ExpectBackendServerStates(backendName(nsGamma, "echo-static"), 1)
	s.ExpectBackendServerStates(backendName(nsGamma, "echo-app"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirPrefix, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestConditionalRouteRuntimePush updates a route whose map value is
// conditional while a neighbour route stays in place. The new entry must be
// pushed through the runtime API: a reload here means the push fell back to
// the reload path (the Execute-guard bug the conformance shared mode found).
func (s *SharedSuite) TestConditionalRouteRuntimePush() {
	s.startEcho(nsDelta, "echo-cond", "echo-cond")
	s.startEcho(nsDelta, "echo-default", "echo-default")
	s.startEcho(nsDelta, "echo-neighbour", "echo-neighbour")

	s.CreateFixturesInNamespace(dirConditional, nsDelta, []string{"gateway.yaml", "route-cond.yaml", "route-neighbour.yaml"})
	defer s.CleanupFixturesInNamespace(dirConditional, nsDelta, []string{"gateway.yaml", "route-cond.yaml", "route-neighbour.yaml"})

	s.expectHeaderRoute(templateHTTPPort, "cond.example", "echo-cond", "echo-default", "yes")
	s.ExpectHTTPEcho(templateHTTPPort, "echo-neighbour", "neighbour.example", "/neighbour", 200)

	s.ExpectBackendServerStates(backendName(nsDelta, "echo-cond"), 1)
	s.ExpectBackendServerStates(backendName(nsDelta, "echo-default"), 1)
	s.ExpectBackendServerStates(backendName(nsDelta, "echo-neighbour"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirConditional, "expectations", "maps"))

	// Let the initial programming settle, then keep the worker PID: a runtime
	// push must not change it.
	pid := s.WaitForNoReloadsAnyMore(30*time.Second, 2*time.Second)

	s.CreateFixturesInNamespace(dirConditional, nsDelta, []string{"route-cond-v2.yaml"})

	s.expectHeaderRoute(templateHTTPPort, "cond.example", "echo-cond", "echo-default", "yes2")
	s.ExpectHTTPEcho(templateHTTPPort, "echo-neighbour", "neighbour.example", "/neighbour", 200)
	// The whole map, runtime side included, must hold the new condition and
	// keep the neighbour's programming.
	s.expectMaps("hug_http_8080", path.Join(dirConditional, "expectations", "maps-after-update"))
	s.ExpectBackendServerStates(backendName(nsDelta, "echo-neighbour"), 1)

	s.ConsistentlyNoReload(pid, 4*time.Second)
}

// TestProtocolConflictOnSamePort serves HTTP on a port first, then asks another
// Gateway for HTTPS on that port: the second listener conflicts and is not
// served, while the first keeps answering.
func (s *SharedSuite) TestProtocolConflictOnSamePort() {
	s.startEcho(nsAlpha, "echo-http", "echo-http")
	s.startEcho(nsBeta, "echo-https", "echo-https")

	s.CreateFixturesInNamespace(dirConflict, nsAlpha, []string{"gateway-http.yaml", "route-http.yaml"})
	defer s.CleanupFixturesInNamespace(dirConflict, nsAlpha, []string{"gateway-http.yaml", "route-http.yaml"})
	s.expectListenerCondition(nsAlpha, "gateway-http", "http",
		gatewayv1.ListenerConditionProgrammed, metav1.ConditionTrue, gatewayv1.ListenerReasonProgrammed)

	s.CreateFixturesInNamespace(dirTLSCertificate, nsBeta, nil)
	s.CreateFixturesInNamespace(dirConflict, nsBeta, []string{"gateway-https.yaml", "route-https.yaml"})
	defer s.CleanupFixturesInNamespace(dirConflict, nsBeta, []string{"gateway-https.yaml", "route-https.yaml"})
	defer s.CleanupFixturesInNamespace(dirTLSCertificate, nsBeta, nil)

	s.ExpectHTTPEcho(templateHTTPPort, "echo-http", "http.conflict.example", "/http", 200)
	// The Gateway's only listener conflicts, so the verdict is reported at the
	// Gateway level and no per-listener status is published.
	s.expectGatewayCondition(nsBeta, "gateway-https",
		gatewayv1.GatewayConditionAccepted, metav1.ConditionFalse, gatewayv1.GatewayReasonListenersNotValid)

	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-http"), 1)
	// The whole map holds the winning listener's route and nothing for the
	// losing HTTPS listener.
	s.expectMaps("hug_http_8080", path.Join(dirConflict, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestUnsupportedProtocolDoesNotConflict keeps listeners asking for a protocol
// the controller does not serve out of conflict detection: they are rejected
// on their protocol, never reported as the one that lost the port.
func (s *SharedSuite) TestUnsupportedProtocolDoesNotConflict() {
	s.startEcho(nsGamma, "echo-good", "echo-good")

	s.CreateFixturesInNamespace(dirUnsupported, nsGamma, []string{"gateway-good.yaml", "route-good.yaml"})
	defer s.CleanupFixturesInNamespace(dirUnsupported, nsGamma, []string{"gateway-good.yaml", "route-good.yaml"})
	s.expectListenerCondition(nsGamma, "gateway-good", "http",
		gatewayv1.ListenerConditionProgrammed, metav1.ConditionTrue, gatewayv1.ListenerReasonProgrammed)

	// One unserved listener on a port a served listener owns, and two unserved
	// listeners alone on another port.
	s.CreateFixturesInNamespace(dirUnsupported, nsBeta, []string{"gateway-invalid.yaml"})
	defer s.CleanupFixturesInNamespace(dirUnsupported, nsBeta, []string{"gateway-invalid.yaml"})
	s.CreateFixturesInNamespace(dirUnsupported, nsDelta, []string{"gateway-invalid-8081.yaml"})
	defer s.CleanupFixturesInNamespace(dirUnsupported, nsDelta, []string{"gateway-invalid-8081.yaml"})
	s.CreateFixturesInNamespace(dirUnsupported, nsAlpha, []string{"gateway-invalid-8081.yaml"})
	defer s.CleanupFixturesInNamespace(dirUnsupported, nsAlpha, []string{"gateway-invalid-8081.yaml"})

	s.ExpectHTTPEcho(templateUnsupportedPort, "echo-good", "good.example", "/good", 200)

	for _, gw := range []struct{ namespace, name string }{
		{nsBeta, "gateway-invalid"},
		{nsDelta, "gateway-invalid"},
		{nsAlpha, "gateway-invalid"},
	} {
		s.expectListenerCondition(gw.namespace, gw.name, "invalid",
			gatewayv1.ListenerConditionAccepted, metav1.ConditionFalse, gatewayv1.ListenerReasonUnsupportedProtocol)
		s.expectNoListenerCondition(gw.namespace, gw.name, "invalid",
			gatewayv1.ListenerConditionConflicted, gatewayv1.ListenerReasonProtocolConflict)
	}

	s.ExpectBackendServerStates(backendName(nsGamma, "echo-good"), 1)
	s.expectMaps("hug_http_9090", path.Join(dirUnsupported, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestListenerSetListenerMerges serves a ListenerSet's contributed listener
// alongside the Gateway's own, on the same port.
func (s *SharedSuite) TestListenerSetListenerMerges() {
	s.startEcho(nsAlpha, "echo-gw", "echo-gw")
	s.startEcho(nsAlpha, "echo-ls", "echo-ls")

	s.CreateFixturesInNamespace(dirListenerSet, nsAlpha, nil)
	defer s.CleanupFixturesInNamespace(dirListenerSet, nsAlpha, nil)

	s.ExpectHTTPEcho(templateHTTPPort, "echo-gw", "gw.example", "/gw", 200)
	s.ExpectHTTPEcho(templateHTTPPort, "echo-ls", "ls.example", "/ls", 200)

	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-gw"), 1)
	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-ls"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirListenerSet, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestTLSSNIDispatch merges two HTTPS listeners on one port and selects the
// route by SNI.
func (s *SharedSuite) TestTLSSNIDispatch() {
	s.startEcho(nsAlpha, "echo-alpha", "echo-alpha")
	s.startEcho(nsBeta, "echo-beta", "echo-beta")

	s.CreateFixturesInNamespace(dirTLSCertificate, nsAlpha, nil)
	defer s.CleanupFixturesInNamespace(dirTLSCertificate, nsAlpha, nil)
	s.CreateFixturesInNamespace(dirTLSCertificate, nsBeta, nil)
	defer s.CleanupFixturesInNamespace(dirTLSCertificate, nsBeta, nil)

	s.applyFixtures(
		fixtureApply{Namespace: nsAlpha, Path: dirTLSSNI, Names: []string{"gateway-alpha.yaml", "route-alpha.yaml"}},
		fixtureApply{Namespace: nsBeta, Path: dirTLSSNI, Names: []string{"gateway-beta.yaml", "route-beta.yaml"}},
	)
	defer s.CleanupFixturesInNamespace(dirTLSSNI, nsAlpha, []string{"gateway-alpha.yaml", "route-alpha.yaml"})
	defer s.CleanupFixturesInNamespace(dirTLSSNI, nsBeta, []string{"gateway-beta.yaml", "route-beta.yaml"})

	s.ExpectHTTPSEcho(templateHTTPSPort, "echo-alpha", "alpha.tls", "alpha.tls", "/alpha", 200)
	s.ExpectHTTPSEcho(templateHTTPSPort, "echo-beta", "beta.tls", "beta.tls", "/beta", 200)

	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-alpha"), 1)
	s.ExpectBackendServerStates(backendName(nsBeta, "echo-beta"), 1)
	s.expectMaps("hug_https_8443", path.Join(dirTLSSNI, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestConcurrentDeploymentsAndUpdates deploys three independent Gateways and
// routes at once, updates one and deletes another while the others keep
// serving. Neighbours must never be collateral damage of each other's
// programming.
func (s *SharedSuite) TestConcurrentDeploymentsAndUpdates() {
	s.startEcho(nsAlpha, "echo-conc", "echo-alpha")
	s.startEcho(nsBeta, "echo-conc", "echo-beta")
	s.startEcho(nsGamma, "echo-conc", "echo-gamma")

	s.applyFixtures(
		fixtureApply{Namespace: nsAlpha, Path: dirConcurrent, Names: []string{"gateway.yaml", "route-alpha.yaml"}},
		fixtureApply{Namespace: nsBeta, Path: dirConcurrent, Names: []string{"gateway.yaml", "route-beta.yaml"}},
		fixtureApply{Namespace: nsGamma, Path: dirConcurrent, Names: []string{"gateway.yaml", "route-gamma.yaml"}},
	)
	defer s.CleanupFixturesInNamespace(dirConcurrent, nsAlpha, []string{"gateway.yaml"})
	defer s.CleanupFixturesInNamespace(dirConcurrent, nsBeta, []string{"gateway.yaml"})
	defer s.CleanupFixturesInNamespace(dirConcurrent, nsGamma, []string{"gateway.yaml"})

	s.expectEchoConcurrently(
		trafficCase{Port: templateHTTPPort, Host: "alpha.conc.example", Path: "/one", Backend: "echo-alpha"},
		trafficCase{Port: templateHTTPPort, Host: "beta.conc.example", Path: "/one", Backend: "echo-beta"},
		trafficCase{Port: templateHTTPPort, Host: "gamma.conc.example", Path: "/one", Backend: "echo-gamma"},
	)
	s.ExpectBackendServerStates(backendName(nsAlpha, "echo-conc"), 1)
	s.ExpectBackendServerStates(backendName(nsBeta, "echo-conc"), 1)
	s.ExpectBackendServerStates(backendName(nsGamma, "echo-conc"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirConcurrent, "expectations", "maps"))
	pid := s.WaitForNoReloadsAnyMore(30*time.Second, 2*time.Second)

	// Update alpha while beta and gamma stay untouched. The new path is a map
	// change only: it must reach HAProxy through the runtime, without a reload.
	s.CreateFixturesInNamespace(dirConcurrent, nsAlpha, []string{"route-alpha-v2.yaml"})
	s.ExpectHTTPEcho(templateHTTPPort, "echo-alpha", "alpha.conc.example", "/v2/two", 200)
	s.ExpectHTTPEcho(templateHTTPPort, "", "alpha.conc.example", "/one", 404)
	s.expectMaps("hug_http_8080", path.Join(dirConcurrent, "expectations", "maps-after-update"))
	s.expectEchoConcurrently(
		trafficCase{Port: templateHTTPPort, Host: "beta.conc.example", Path: "/two", Backend: "echo-beta"},
		trafficCase{Port: templateHTTPPort, Host: "gamma.conc.example", Path: "/two", Backend: "echo-gamma"},
	)
	s.ConsistentlyNoReload(pid, 3*time.Second)

	// Delete beta's route: only beta goes away, and its map entry is purged.
	s.CleanupFixturesInNamespace(dirConcurrent, nsBeta, []string{"route-beta.yaml"})
	s.ExpectHTTPEcho(templateHTTPPort, "", "beta.conc.example", "/three", 404)
	s.expectMaps("hug_http_8080", path.Join(dirConcurrent, "expectations", "maps-after-delete"))
	s.expectEchoConcurrently(
		trafficCase{Port: templateHTTPPort, Host: "alpha.conc.example", Path: "/v2/three", Backend: "echo-alpha"},
		trafficCase{Port: templateHTTPPort, Host: "gamma.conc.example", Path: "/three", Backend: "echo-gamma"},
	)
	s.expectStableNoReload()
}

// TestServerRemovalLeavesNothingReady removes the endpoint of a served backend
// while the Service and route stay. The controller must take the server out of
// traffic through the runtime (no reload) and never leave it administratively
// ready: it is either deleted or left in maintenance waiting for a reload.
func (s *SharedSuite) TestServerRemovalLeavesNothingReady() {
	backend := s.startEndpointBackend(nsDelta, "echo-removal", "echo-removal")
	s.CreateFixturesInNamespace(dirServerRemoval, nsDelta, nil)
	defer s.CleanupFixturesInNamespace(dirServerRemoval, nsDelta, nil)

	s.ExpectHTTPEcho(templateHTTPPort, "echo-removal", "removal.example", "/one", 200)
	s.ExpectBackendServerStates(backendName(nsDelta, "echo-removal"), 1)
	s.expectMaps("hug_http_8080", path.Join(dirServerRemoval, "expectations", "maps"))

	pid := s.WaitForNoReloadsAnyMore(30*time.Second, 2*time.Second)

	// Remove only the EndpointSlice: the Service and route remain.
	s.Require().NoError(backend.Cleanup(s.IntTest().Ctx))

	s.ExpectHTTPEcho(templateHTTPPort, "", "removal.example", "/two", http.StatusServiceUnavailable)
	s.ExpectBackendServersNotReady(backendName(nsDelta, "echo-removal"))
	s.ConsistentlyNoReload(pid, 3*time.Second)
}

// TestBackendCRServerWeight checks that a Backend CR's default_server.weight
// reaches the runtime servers, and that such a server is still UP and ready.
func (s *SharedSuite) TestBackendCRServerWeight() {
	s.startEndpointBackend(nsDelta, "echo-weight", "echo-weight")
	s.CreateFixturesInNamespace(dirWeight, nsDelta, nil)
	defer s.CleanupFixturesInNamespace(dirWeight, nsDelta, nil)

	s.ExpectHTTPEcho(templateHTTPPort, "echo-weight", "weight.example", "/one", 200)
	// A Backend CR is merged into the generated backend, whose name then carries
	// a content hash: resolve it by the generated prefix.
	weightBackend := s.BackendNamed(strings.TrimSuffix(backendName(nsDelta, "echo-weight"), "_"))
	s.ExpectBackendServerStatesWithWeight(weightBackend, 1, "50")
	s.expectMaps("hug_http_8080", path.Join(dirWeight, "expectations", "maps"))
	s.expectStableNoReload()
}

// TestBackendlessRuleUsesCompat checks the GWAPICompat behaviour the
// conformance shared run relies on: a routing rule with no usable backend
// answers 500, so it is distinct from a request no route matches (404).
func (s *SharedSuite) TestBackendlessRuleUsesCompat() {
	s.CreateFixturesInNamespace(dirBackendlessRule, nsGamma, nil)
	defer s.CleanupFixturesInNamespace(dirBackendlessRule, nsGamma, nil)

	s.ExpectHTTPEcho(templateHTTPPort, "", "compat.example", "/compat", http.StatusInternalServerError)
	s.expectListenerCondition(nsGamma, "gateway-compat", "http",
		gatewayv1.ListenerConditionProgrammed, metav1.ConditionTrue, gatewayv1.ListenerReasonProgrammed)
	s.expectMaps("hug_http_8080", path.Join(dirBackendlessRule, "expectations", "maps"))
	s.expectStableNoReload()
}

// expectHeaderRoute asserts the header-matched route reaches matched and the
// same host without the header reaches fallback.
func (s *SharedSuite) expectHeaderRoute(port int, host, matched, fallback, headerValue string) {
	client := s.NewHTTPClient(port)
	s.ExpectHTTP(client,
		requestWithHeader(host, "/cond", "X-Match", headerValue),
		echoExpectation(matched, host, "/cond"))
	s.ExpectHTTP(client,
		requestWithHeader(host, "/cond", "", ""),
		echoExpectation(fallback, host, "/cond"))
}
