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

package ingress

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"path"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
)

type IngressTestSuite struct {
	IngressSuite
}

func TestIngressTestSuite(t *testing.T) {
	suite.Run(t, new(IngressTestSuite))
}

// An Ingress whose IngressClass is bound to the controller (bare
// haproxy.org/ingress-controller name, matching the integration controller
// which runs with no --ingress-class) is translated into a synthetic HTTPRoute
// attached to the synthetic ingress gateway, so the referenced Service backend
// is created.
func (s *IngressTestSuite) Test_Ingress_Accepted() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "ok")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)
}

// When two Ingresses are created in the same batch, one bound to the controller
// and one bound to a foreign controller, only the eligible one is translated.
// The eligible backend acts as a synchronisation barrier: once it exists the
// batch has been processed, so the foreign Ingress backend must be absent.
func (s *IngressTestSuite) Test_Ingress_NotAccepted_ForeignController() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "foreign_controller")
	manifests := []string{
		"ingressclass-hug.yaml", "ingressclass-foreign.yaml",
		"http-echo.yaml", "http-echo-foreign.yaml",
		"ingress-hug.yaml", "ingress-foreign.yaml",
	}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the eligible Ingress backend is created.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	// The foreign-controller Ingress must not have produced a backend.
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, "hug_e2e-tests-ingress_http-echo-foreign_80__")

	// Only the eligible Ingress is served; the foreign one's host has no route.
	s.ExpectHTTPEcho(8080, "http-echo", "hug.ingress", "/path1", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "foreign.ingress", "/path1", http.StatusNotFound)
}

// An Ingress backend that references its Service port by name is resolved to the
// Service's numeric port, so the backend is created just like a numeric-port one.
func (s *IngressTestSuite) Test_Ingress_NamedServicePort() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "named_port")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Service port "web" resolves to 80, so the backend name uses 80.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	s.ExpectHTTPEcho(8080, "http-echo", "named.ingress", "/named", http.StatusOK)
}

// Deleting the IngressClass an Ingress depends on must re-evaluate the Ingress
// and remove its backend, without a controller restart. Re-evaluation on an
// IngressClass change is driven by the Ingress builder consuming
// Updates.IngressClasses plus the IngressClass enqueue edge.
func (s *IngressTestSuite) Test_Ingress_BackendRemovedWhenIngressClassDeleted() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "ok")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	// The IngressClass is deleted mid-test; only the rest is cleaned up at the end.
	defer s.CleanupFixtures(fixturePath, []string{"http-echo.yaml", "ingress.yaml"})

	const backendName = "hug_e2e-tests-ingress_http-echo_80__"
	// Barrier: the Ingress is accepted and its backend is built.
	s.expectBackendExists(backendName)
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)

	// Delete only the IngressClass: the Ingress becomes ineligible and its
	// backend must be removed.
	s.CleanupFixtures(fixturePath, []string{"ingressclass.yaml"})
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, backendName)
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusNotFound)
}

// Adding the gate.v3.haproxy.org/cr-backend annotation to an Ingress's target
// Service after the Ingress backend is already built must re-reconcile the
// Ingress and merge the referenced Backend CR into its (ingress-origin) backend.
// This exercises the Ingress controller's Service watch, which must stay
// registered alongside its other secondary watches.
func (s *IngressTestSuite) Test_Ingress_ServiceBackendCRAppliedWhenAnnotationAddedLater() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "service_backend_cr")
	manifests := []string{"ingressclass.yaml", "be-svc.yaml", "deploy-service.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	const backendName = "hug_e2e-tests-ingress_http-echo_80__"
	// Barrier: the backend exists with the default server timeout (the Service
	// has no backend-cr annotation yet, so be-svc is not merged).
	s.expectBackendExists(backendName)
	s.expectBackendServerTimeout(backendName, 50000)
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)

	// Add the Service-level annotation: the Ingress must be re-reconciled and its
	// backend merged with be-svc (server_timeout 71000).
	s.CreateFixtures(fixturePath, []string{"service-annotated.yaml"})
	s.expectBackendServerTimeout(backendName, 71000)
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)
}

// An Ingress whose cr-backend annotation points to a HUG (gate) Backend CR uses
// the wrong CR type: an Ingress may only reference a foreign
// ingress.v3.haproxy.org Backend. The reference must be ignored (not merged),
// but the backend must still be built with defaults — matching a Gateway API
// route with a wrong-type cr-backend, rather than being set aside.
func (s *IngressTestSuite) Test_Ingress_MistypedCRBackend_StillBuildsBackend() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "mistyped_crbackend")
	manifests := []string{"ingressclass.yaml", "be-gate.yaml", "deploy-service.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// The backend name carries the ExtensionRef filter hash, so match by prefix.
	be := s.expectBackendByPrefix("hug_e2e-tests-ingress_http-echo_80_")
	// The gate CR was ignored (foreign-only for Ingress), so the server timeout
	// is the default, not the CR's 71000.
	s.Require().NotNil(be.ServerTimeout)
	s.Require().Equal(int64(50000), *be.ServerTimeout,
		"the mistyped gate Backend CR must be ignored, not merged")

	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)
}

// An Ingress created before its IngressClass is ineligible; adding the matching
// IngressClass afterwards must re-evaluate the Ingress and create its backend
// without a controller restart. A second, already-eligible Ingress is used as a
// synchronisation barrier so the target Ingress is provably seen as ineligible
// before its class is added.
func (s *IngressTestSuite) Test_Ingress_BackendAppearsWhenIngressClassAddedLater() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "ingressclass_added")
	initial := []string{
		"ic-barrier.yaml", "svc-barrier.yaml", "ing-barrier.yaml",
		"svc-target.yaml", "ing-target.yaml",
	}
	s.CreateFixtures(fixturePath, initial)
	defer s.CleanupFixtures(fixturePath, append(initial, "ic-target.yaml"))

	const barrierBackend = "hug_e2e-tests-ingress_http-echo-barrier_80__"
	const targetBackend = "hug_e2e-tests-ingress_http-echo-target_80__"

	// Barrier: the eligible Ingress backend exists, so the batch (including the
	// ineligible target Ingress) has been processed.
	s.expectBackendExists(barrierBackend)
	s.ExpectBackendsDoNotExist(s.IntTest().Ctx, targetBackend)
	s.ExpectHTTPEcho(8080, "http-echo-barrier", "barrier.ingress", "/path1", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo-target", "target.ingress", "/path1", http.StatusNotFound)

	// Add the target IngressClass: the target Ingress must be re-evaluated and
	// its backend created.
	s.CreateFixtures(fixturePath, []string{"ic-target.yaml"})
	s.expectBackendExists(targetBackend)
	s.ExpectHTTPEcho(8080, "http-echo-target", "target.ingress", "/path1", http.StatusOK)
}

// An Ingress with spec.tls must bring up the synthetic https listener: its
// TLS secret is loaded as the listener certificate, so the https frontend is
// programmed and its route maps exist. Without a certificate the https listener
// would be invalid and dropped.
func (s *IngressTestSuite) Test_Ingress_TLSBringsUpHTTPSListener() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "tls")
	manifests := []string{"ingressclass.yaml", "secret.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is accepted and its backend built.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	// The https frontend is programmed (its maps exist on disk and in HAProxy's
	// runtime) because the TLS secret provides a certificate for the synthetic
	// https listener.
	s.ExpectMapContents("hug_https_8443", path.Join(fixturePath, "expectations", "maps"))

	// Real HTTPS traffic: terminate TLS on the synthetic listener and reach the
	// plain-HTTP backend.
	echoBackend := func(r httpclient.Response) bool {
		var got httpclient.EchoResponse
		return r.JSON(&got) == nil &&
			got.Backend == "http-echo" &&
			got.Host == "offload.haproxy"
	}
	client := s.NewHTTPSClient(8443, "offload.haproxy")
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: "offload.haproxy", Path: "/"},
		httpclient.Expectation{Status: http.StatusOK, Check: echoBackend})
}

// The https listener is shared by every Ingress. A second Ingress naming a
// Secret that does not exist must not take it away from the first one: the
// missing certificate is left out and the listener keeps the usable one.
func (s *IngressTestSuite) Test_Ingress_MissingTLSSecretKeepsSharedHTTPS() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "tls")
	manifests := []string{"ingressclass.yaml", "secret.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	// The https frontend is programmed (its maps exist on disk and in HAProxy's
	// runtime) because the TLS secret provides a certificate for the synthetic
	// https listener.
	s.ExpectMapContents("hug_https_8443", path.Join(fixturePath, "expectations", "maps"))
	s.ExpectHTTPSEcho(8443, "http-echo", "offload.haproxy", "offload.haproxy", "/", http.StatusOK)

	typoPath := path.Join(utils.GetCRDFixturePath(), "basic", "tls_missing_secret")
	typoManifests := []string{"ingress-typo.yaml"}
	s.CreateFixtures(typoPath, typoManifests)
	defer s.CleanupFixtures(typoPath, typoManifests)

	// Barrier: the second Ingress is programmed on the shared frontends.
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations-after-missing-secret-ingress", "maps"))

	s.ExpectCrtLists(s.IntTest().Ctx,
		s.YamlToCrtLists(path.Join(fixturePath, "expectations-after-missing-secret-ingress", "crtlists.yaml")))
	// The missing certificate is left out of the crt-list, but the shared https
	// listener stays programmed and still routes both hosts.
	s.ExpectMapContents("hug_https_8443", path.Join(fixturePath, "expectations-after-missing-secret-ingress", "maps"))
	s.ExpectHTTPSEcho(8443, "http-echo", "offload.haproxy", "offload.haproxy", "/", http.StatusOK)
	s.ExpectHTTPSEcho(8443, "http-echo", "typo.haproxy", "typo.haproxy", "/", http.StatusOK)
}

// An Ingress with only a default backend (no rules) must still produce a
// backend for the referenced Service, mirroring kubernetes-ingress. Before
// default-backend support this Ingress translated to nothing.
func (s *IngressTestSuite) Test_Ingress_DefaultBackendBuildsBackend() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "default_backend")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")

	// The default backend is a hostless fallback: any host and path reach it.
	s.ExpectHTTPEcho(8080, "http-echo", "any.ingress", "/", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "any.ingress", "/anything", http.StatusOK)
}

// Ingress pathType must route to the matching HAProxy map: an Exact path lands
// in the exact-match map and a Prefix path in the prefix-match map, never
// swapped. Both paths target the same Service, so they share one backend and
// differ only by their routing map entry.
func (s *IngressTestSuite) Test_Ingress_PathTypeRoutesToCorrectMap() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "pathtype")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is accepted and its backend built.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")

	// The expected maps keep /exact in path_exact.map and /prefix in
	// path_prefix.map, so a swap fails the assertion. ExpectMapContents checks
	// the files and the maps HAProxy serves from its runtime.
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))

	// Real traffic: Exact only matches its own path, Prefix matches the subtree.
	echoBackend := func(r httpclient.Response) bool {
		var got httpclient.EchoResponse
		return r.JSON(&got) == nil &&
			got.Backend == "http-echo" &&
			got.Host == "example.ingress"
	}
	client := s.NewHTTPClient(8080)
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: "example.ingress", Path: "/exact"},
		httpclient.Expectation{Status: http.StatusOK, Check: echoBackend})
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: "example.ingress", Path: "/exact/child"},
		httpclient.Expectation{Status: http.StatusNotFound})
	s.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: "example.ingress", Path: "/prefix/child"},
		httpclient.Expectation{Status: http.StatusOK, Check: echoBackend})
}

// A managed Ingress must have its LoadBalancer status populated with the
// controller address. A HUG Service (identified by its label) of type
// ExternalName provides a deterministic hostname, which must appear in the
// Ingress status.loadBalancer.ingress.
func (s *IngressTestSuite) Test_Ingress_LoadBalancerStatusAdvertisesControllerAddress() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "status_address")
	manifests := []string{"hug-service.yaml", "ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is accepted and wired through.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	// Its LoadBalancer status advertises the controller address.
	s.expectIngressLBHostname("ingress-echo", "hug.example.com")
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)
}

// An Ingress with no TLS must not produce an empty-named frontend: the synthetic
// https listener is dropped when it has no certificate, so no "hug_" maps
// directory (LinkID + "_" + empty virtual listener name) is created.
func (s *IngressTestSuite) Test_Ingress_NoEmptyNameFrontendWithoutTLS() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "ok")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is wired through, so the maps have been written.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	s.expectMapDirAbsent("hug_")
	// The http listener still routes the Ingress normally.
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)
}

// A multi-host Ingress declares several rules, each with its own host. Every
// rule becomes an independent synthetic HTTPRoute carrying a single hostname, so
// both hosts must appear as separate entries in the listener route exact-match
// map and each rule's path in the path-prefix map. This mirrors kubernetes-ingress
// serving distinct virtual hosts from one Ingress. The two rules target the same
// Service, so they share one backend and differ only by host and path.
func (s *IngressTestSuite) Test_Ingress_MultiHostRoutesPerHost() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "multihost")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is accepted and its (shared) backend built.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")

	// Both hosts are routed independently (one listener-route entry each) and
	// each rule's path is programmed in the prefix-match map, in the files and
	// in HAProxy's runtime maps.
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))

	// Each host is served on its own path and does not fall through to the other.
	s.ExpectHTTPEcho(8080, "http-echo", "a.ingress", "/a", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "b.ingress", "/b", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "a.ingress", "/b", http.StatusNotFound)
	s.ExpectHTTPEcho(8080, "http-echo", "b.ingress", "/a", http.StatusNotFound)
}

// An Ingress and a Gateway API HTTPRoute must coexist when their listeners land
// on the same port: HUG builds one virtual listener per port, so the frontend
// carries entries from both origins. The two routes target the same Service
// port, so they also share one backend. Their map keys stay distinct because
// the listener key prefixes them (default/ing:gateway_http vs <ns>/gateway_http).
func (s *IngressTestSuite) Test_Ingress_And_HTTPRoute_ShareFrontendAndBackend() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "mixed")
	manifests := []string{
		"ingressclass.yaml", "gatewayclass.yaml", "http-echo.yaml",
		"ingress.yaml", "gateway.yaml", "route.yaml",
	}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Service backend both routes point at exists. The map check is
	// the real assertion: it requires the ingress entry and the HTTPRoute entry
	// in the same listener-route and path maps, in the files and in HAProxy's
	// runtime maps, and both pointing at that one backend name.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))

	// Both origins reach the one shared backend over the same frontend.
	s.ExpectHTTPEcho(8080, "http-echo", "ingress.example", "/from-ingress", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "api.gateway.example", "/from-route", http.StatusOK)
}

// Deleting the Ingress must drop only the synthetic route's entries from the
// frontend it shares with a Gateway API HTTPRoute. The synthetic gateway's
// listeners stay declared, so their listener-map entries remain, and the
// HTTPRoute keeps both its listener-route and path entries -- as does the
// backend it owns on its own after the Ingress is gone.
func (s *IngressTestSuite) Test_Ingress_DeletionKeepsHTTPRouteInSharedFrontend() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "mixed")
	manifests := []string{
		"ingressclass.yaml", "gatewayclass.yaml", "http-echo.yaml",
		"ingress.yaml", "gateway.yaml", "route.yaml",
	}
	s.CreateFixtures(fixturePath, manifests)
	// The Ingress is deleted mid-test; only the rest is cleaned up at the end.
	defer s.CleanupFixtures(fixturePath, []string{
		"ingressclass.yaml", "gatewayclass.yaml", "http-echo.yaml", "gateway.yaml", "route.yaml",
	})

	const backendName = "hug_e2e-tests-ingress_http-echo_80__"
	s.expectBackendExists(backendName)
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))
	s.ExpectHTTPEcho(8080, "http-echo", "ingress.example", "/from-ingress", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "api.gateway.example", "/from-route", http.StatusOK)

	// Delete only the Ingress: its synthetic route entries must go, the
	// HTTPRoute's must stay.
	s.CleanupFixtures(fixturePath, []string{"ingress.yaml"})
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations-after-ingress-deletion", "maps"))
	s.ExpectHTTPEcho(8080, "http-echo", "ingress.example", "/from-ingress", http.StatusNotFound)
	s.ExpectHTTPEcho(8080, "http-echo", "api.gateway.example", "/from-route", http.StatusOK)

	// The backend is still referenced by the HTTPRoute, so deleting the
	// Ingress must not have removed it. Checked after the maps settled, so the
	// cycle that rewrote them has completed.
	s.expectBackendExists(backendName)
}

// Deleting the HTTPRoute must drop only its entries from the frontend it shares
// with an Ingress. The Gateway's listener stays declared, so its listener-map
// entry remains, and the Ingress keeps its listener-route and path entries --
// as does the backend the Ingress still owns after the HTTPRoute is gone.
func (s *IngressTestSuite) Test_HTTPRoute_DeletionKeepsIngressInSharedFrontend() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "mixed")
	manifests := []string{
		"ingressclass.yaml", "gatewayclass.yaml", "http-echo.yaml",
		"ingress.yaml", "gateway.yaml", "route.yaml",
	}
	s.CreateFixtures(fixturePath, manifests)
	// The HTTPRoute is deleted mid-test; only the rest is cleaned up at the end.
	defer s.CleanupFixtures(fixturePath, []string{
		"ingressclass.yaml", "gatewayclass.yaml", "http-echo.yaml", "ingress.yaml", "gateway.yaml",
	})

	const backendName = "hug_e2e-tests-ingress_http-echo_80__"
	s.expectBackendExists(backendName)
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))
	s.ExpectHTTPEcho(8080, "http-echo", "ingress.example", "/from-ingress", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "api.gateway.example", "/from-route", http.StatusOK)

	// Delete only the HTTPRoute: its entries must go, the Ingress's must stay.
	s.CleanupFixtures(fixturePath, []string{"route.yaml"})
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations-after-httproute-deletion", "maps"))
	s.ExpectHTTPEcho(8080, "http-echo", "ingress.example", "/from-ingress", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "api.gateway.example", "/from-route", http.StatusNotFound)

	// The Ingress still references the backend, so it must survive the route's
	// deletion. Checked after the maps settled, so the cycle completed.
	s.expectBackendExists(backendName)
}

// DIAGNOSTIC: deleting an Ingress must purge its host->route entry from the
// shared listener route map, not just its backend. A lingering entry on the
// shared synthetic-gateway frontend would shadow another Ingress that later
// claims the same host, routing it to a now-absent backend.
func (s *IngressTestSuite) Test_Ingress_MapClearedWhenIngressDeleted() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "ok")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, []string{"ingressclass.yaml", "http-echo.yaml"})

	// ok/ingress.yaml routes host example.ingress.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusOK)

	// Delete only the Ingress: its listener route entry must disappear from the
	// files and from HAProxy's runtime maps, so the deleted host cannot be
	// routed to a backend that is gone.
	s.CleanupFixtures(fixturePath, []string{"ingress.yaml"})
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations-after-ingress-deletion", "maps"))
	s.ExpectHTTPEcho(8080, "http-echo", "example.ingress", "/path1", http.StatusNotFound)
}

// A wildcard host ("*.<suffix>") must be routed through the listener route
// wildcard-match map, never the exact-match map. The Ingress builder passes the
// rule host verbatim as the synthetic route's hostname, and the route manager
// classifies "*."-prefixed hostnames as wildcards, mirroring kubernetes-ingress
// serving a whole subdomain from one rule.
func (s *IngressTestSuite) Test_Ingress_WildcardHostRoutesToWildcardMap() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "wildcard")
	manifests := []string{"ingressclass.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is accepted and its backend built.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")

	// The expected maps hold the wildcard host in listener_route_wildcard_match
	// (as a reversed suffix) and leave listener_route_exact_match empty, in the
	// files and in HAProxy's runtime maps.
	s.ExpectMapContents("hug_http_8080", path.Join(fixturePath, "expectations", "maps"))

	// The wildcard serves a subdomain, not the bare suffix.
	s.ExpectHTTPEcho(8080, "http-echo", "foo.wildcard.ingress", "/w", http.StatusOK)
	s.ExpectHTTPEcho(8080, "http-echo", "wildcard.ingress", "/w", http.StatusNotFound)
}

// A second Secret can bring several files to the shared list. Removing one
// member must leave both hosts and both canonical certificates in service.
func (s *IngressTestSuite) Test_Ingress_TLSBundleMemberLifecycle() {
	fixture := path.Join(utils.GetCRDFixturePath(), "basic", "sni")
	manifests := []string{"ingressclass.yaml", "offload-secret.yaml", "http-echo.yaml", "ingress.yaml"}
	s.CreateFixtures(fixture, manifests)
	defer s.CleanupFixtures(fixture, manifests)

	test := s.IntTest()
	const frontend = "https_8443"
	paths := s.YamlToCrtList(frontend, path.Join(fixture, "expectations", "crtlists.yaml"))
	s.Require().Len(paths, 2)
	s.ExpectCrtList(test.Ctx, frontend, paths[:1])
	s.ExpectHTTPSEcho(8443, "http-echo", "offload.haproxy", "offload.haproxy", "/", http.StatusOK)

	cfg, err := httpclient.SelfSignedTLSConfig("offload2.haproxy")
	s.Require().NoError(err)
	pair := cfg.Certificates[0]
	der, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	s.Require().NoError(err)
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	secret := &corev1.Secret{
		Namespace: test.Namespace, Name: "offload2", Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey: crt, corev1.TLSPrivateKeyKey: key,
			"ecdsa.crt": crt, "ecdsa.key": key,
		},
	}
	s.Require().NoError(test.Client.Create(test.Ctx, secret))
	defer func() { s.Require().NoError(test.Client.Delete(test.Ctx, secret)) }()

	member := paths[1] + ".ecdsa"
	s.ExpectCrtList(test.Ctx, frontend, append(paths, member))
	s.ExpectCertificateLoaded(test.Ctx, member, "/CN=offload2.haproxy")
	s.ExpectHTTPSEcho(8443, "http-echo", "offload2.haproxy", "offload2.haproxy", "/", http.StatusOK)

	delete(secret.Data, "ecdsa.crt")
	delete(secret.Data, "ecdsa.key")
	s.Require().NoError(test.Client.Update(test.Ctx, secret))
	s.ExpectCrtList(test.Ctx, frontend, paths)
	s.ExpectCertificates(test.Ctx, s.YamlToCertificates(path.Join(fixture, "expectations", "certificates.yaml")))
	s.WaitForApplyIdle()
	s.Require().NoFileExists(member)
	s.ExpectHTTPSEcho(8443, "http-echo", "offload.haproxy", "offload.haproxy", "/", http.StatusOK)
	s.ExpectHTTPSEcho(8443, "http-echo", "offload2.haproxy", "offload2.haproxy", "/", http.StatusOK)
}

// An Ingress may pair several hosts with their own TLS certificates. HUG loads
// every referenced secret into the single https listener crt-list, so HAProxy
// can select the right certificate per connection by SNI. This asserts both
// certificates are present in the crt-list, mirroring kubernetes-ingress serving
// multiple hosts, each with its own certificate, from one https bind.
func (s *IngressTestSuite) Test_Ingress_TLSMultipleCertsInCrtList() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "basic", "sni")
	manifests := []string{
		"ingressclass.yaml", "offload-secret.yaml", "offload2-secret.yaml",
		"http-echo.yaml", "ingress.yaml",
	}
	s.CreateFixtures(fixturePath, manifests)
	defer s.CleanupFixtures(fixturePath, manifests)

	// Barrier: the Ingress is accepted and its backend built.
	s.expectBackendExists("hug_e2e-tests-ingress_http-echo_80__")

	// Both certificates are loaded into the https listener's crt-list, so HAProxy
	// can offload either host by SNI.
	s.ExpectCrtLists(s.IntTest().Ctx,
		s.YamlToCrtLists(path.Join(fixturePath, "expectations", "crtlists.yaml")))

	// The per-host certificates are usable, identified by their subject CN.
	s.ExpectCertificates(s.IntTest().Ctx,
		s.YamlToCertificates(path.Join(fixturePath, "expectations", "certificates.yaml")))

	// Both hosts terminate on the one https listener and reach the backend.
	s.ExpectHTTPSEcho(8443, "http-echo", "offload.haproxy", "offload.haproxy", "/", http.StatusOK)
	s.ExpectHTTPSEcho(8443, "http-echo", "offload2.haproxy", "offload2.haproxy", "/", http.StatusOK)
}
