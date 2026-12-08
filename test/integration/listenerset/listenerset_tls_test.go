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

package listenerset

import (
	"net/http"
	"path"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The three cases in this file assert what the TLS *configuration* owes, not only what the
// verdicts conclude: which certificate HAProxy loaded, and what the frontend's crt-list
// holds. An entry contributed by a ListenerSet is a second origin for a certificate --
// GEP-1713 gives it its own reference scope -- and the crt-list of a port both origins
// share is where those two origins have to meet.
//
// The expectations live in each fixture's expectations/ directory. The base helpers used
// here are scoped to one frontend and one certificate, so a suite where several cases
// bring certificates does not depend on another case's teardown for a count.

// listenerSetCertificateGrant builds, in the Secret's namespace, a grant for a
// cross-namespace certificateRef. fromKind is the resource the grant names as the one
// holding the reference, which is what decides whether it covers a ListenerSet entry.
func (s *ListenerSetSuite) listenerSetCertificateGrant(name, fromKind, toSecretName string) *gatewayv1.ReferenceGrant {
	return &gatewayv1.ReferenceGrant{
		Name: name, Namespace: secretNamespace,
		Spec: gatewayv1.ReferenceGrantSpec{
			From: []gatewayv1.ReferenceGrantFrom{{
				Group:     gatewayv1.Group(gatewayv1.GroupName),
				Kind:      gatewayv1.Kind(fromKind),
				Namespace: gatewayv1.Namespace(s.IntTest().Namespace),
			}},
			To: []gatewayv1.ReferenceGrantTo{{
				Group: "", Kind: "Secret", Name: new(gatewayv1.ObjectName(toSecretName)),
			}},
		},
	}
}

// Test_6_TLS_Two_Origins is one port served by the Gateway's own HTTPS listener and by an
// entry a ListenerSet contributes, each with a certificate of its own and its own
// hostname. The frontend is one, so its crt-list is one, and it has to hold both
// certificates: a contributed entry's TLS configuration comes down to exactly that.
//
// The entry's certificateRef names a Secret of the same namespace, which needs no grant --
// that is the point of the case. The two cross-namespace ones follow.
func (s *ListenerSetSuite) Test_6_TLS_Two_Origins() {
	fixtureDir := "6-tls-two-origins"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)
	s.ExemptHTTP("asserts TLS certificates and the shared crt-list; the fixture has no Route")

	ctx := s.IntTest().Ctx
	ns := s.IntTest().Namespace
	frontend := "https_31445"

	s.ExpectListenerSetStatus(ctx, ns, "listenerset-tls", expectationPath(fixturePath, "status.yaml"))
	s.ExpectAttachedListenerSets(ctx, ns, "hug-gateway", 1)

	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists.yaml")))
	s.ExpectCertificatesLoaded(ctx,
		s.YamlToCertificates(path.Join(fixturePath, "expectations", "certificates.yaml")))

	// The entry's hostname is what picks it out of that shared frontend, and the map line
	// is attributed to the ListenerSet that declares it, not to the Gateway.
	s.ExpectMapEntryMentions("hug_"+frontend+"/listener_exact_match.map", "ls-tls.haproxy",
		[]string{"listenerset-tls"}, nil)
}

// Test_7_TLS_ReferenceGrant_From_The_ListenerSet is a certificateRef crossing a namespace:
// it resolves only through a grant naming the ListenerSet that holds the reference. This
// case asserts the certificate as well as the condition, which is what tells the
// resolution from the configuration: the frontend's crt-list gains the entry's
// certificate exactly when the grant appears.
//
// Written as two steps because that is also the only way to exercise the ListenerSet
// controller's ReferenceGrant edge: a grant event has to re-enqueue a ListenerSet that did
// not change, or the entry stays refused until something else touches it.
func (s *ListenerSetSuite) Test_7_TLS_ReferenceGrant_From_The_ListenerSet() {
	fixtureDir := "7-tls-reference-grant"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtureDir)
	inTestNamespace := []string{"gatewayclass.yaml", "gateway.yaml", "listenerset.yaml", "route.yaml", "http-echo.yaml", "offload-secret.yaml"}
	s.CreateFixtures(fixturePath, inTestNamespace)
	// The manifest list is given explicitly, the way the ReferenceGrant case does it: a
	// bare cleanup walks every file of the directory in the test namespace and fails on a
	// Secret that lives in another one.
	defer s.CleanupFixtures(fixturePath, inTestNamespace)

	ctx := s.IntTest().Ctx
	ns := s.IntTest().Namespace
	frontend := "https_31444"
	lsetName := "listenerset-grant"

	s.CreateFixturesInNamespace(fixturePath, secretNamespace, []string{"ls-grant-cert.yaml"})
	defer s.CleanupFixturesInNamespace(fixturePath, secretNamespace, []string{"ls-grant-cert.yaml"})

	// Nothing permits the reference yet, so the entry keeps ResolvedRefs=False and its
	// certificate is not configured: the shared frontend serves the Gateway's own
	// certificate only. The whole condition set is asserted, not only the refused
	// reference: acceptance is not a reference problem, and programmation is denied
	// because of the refusal.
	s.ExpectListenerSetStatus(ctx, ns, lsetName, expectationPath(fixturePath, "status-without-grant.yaml"))
	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists-without-grant.yaml")))
	s.ExpectHTTPSEcho(31444, "http-echo", "ls-grant-tls.haproxy", "ls-grant-tls.haproxy", "/", http.StatusNotFound)

	grant := s.listenerSetCertificateGrant("allow-listener-set-cert", "ListenerSet", "ls-grant-cert")
	s.Require().NoError(utils.CreateRuntimeObject(ctx, s.IntTest().Client, grant, true))
	defer func() {
		_ = utils.DeleteRuntimeObject(ctx, s.IntTest().Client, grant, false)
	}()

	s.ExpectListenerSetStatus(ctx, ns, lsetName, expectationPath(fixturePath, "status-with-grant.yaml"))
	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists-with-grant.yaml")))
	s.ExpectCertificatesLoaded(ctx,
		s.YamlToCertificates(path.Join(fixturePath, "expectations", "certificates-entry.yaml")))
	s.ExpectHTTPSEcho(31444, "http-echo", "ls-grant-tls.haproxy", "ls-grant-tls.haproxy", "/", http.StatusOK)
}

// Test_8_TLS_Grant_Naming_The_Gateway_Does_Not_Cover is the same reference as case 7, with
// the grant naming the parent Gateway instead of the ListenerSet. GEP-1713 keeps the two
// scopes apart, and the consequence is a data-plane one: the entry stays refused and its
// certificate stays out of the crt-list.
//
// The case adds the grant that does cover it afterwards, so the refusal is shown to be the
// missing permission rather than a setup that could not have worked either way.
func (s *ListenerSetSuite) Test_8_TLS_Grant_Naming_The_Gateway_Does_Not_Cover() {
	fixtureDir := "8-tls-grant-names-the-gateway"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtureDir)
	inTestNamespace := []string{"gatewayclass.yaml", "gateway.yaml", "listenerset.yaml", "route.yaml", "http-echo.yaml", "offload-secret.yaml"}
	s.CreateFixtures(fixturePath, inTestNamespace)
	defer s.CleanupFixtures(fixturePath, inTestNamespace)

	ctx := s.IntTest().Ctx
	ns := s.IntTest().Namespace
	frontend := "https_8443"
	lsetName := "listenerset-grant-wrong-origin"

	s.CreateFixturesInNamespace(fixturePath, secretNamespace, []string{"ls-grant-cert.yaml"})
	defer s.CleanupFixturesInNamespace(fixturePath, secretNamespace, []string{"ls-grant-cert.yaml"})

	wrongOrigin := s.listenerSetCertificateGrant("allow-gateway-cert", "Gateway", "ls-grant-cert")
	s.Require().NoError(utils.CreateRuntimeObject(ctx, s.IntTest().Client, wrongOrigin, true))
	defer func() {
		_ = utils.DeleteRuntimeObject(ctx, s.IntTest().Client, wrongOrigin, false)
	}()

	s.ExpectListenerSetStatus(ctx, ns, lsetName, expectationPath(fixturePath, "status-wrong-origin.yaml"))
	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists-wrong-origin.yaml")))
	s.ExpectHTTPSEcho(8443, "http-echo", "ls-wrong-origin.haproxy", "ls-wrong-origin.haproxy", "/", http.StatusNotFound)

	rightOrigin := s.listenerSetCertificateGrant("allow-listener-set-cert", "ListenerSet", "ls-grant-cert")
	s.Require().NoError(utils.CreateRuntimeObject(ctx, s.IntTest().Client, rightOrigin, true))
	defer func() {
		_ = utils.DeleteRuntimeObject(ctx, s.IntTest().Client, rightOrigin, false)
	}()

	s.ExpectListenerSetStatus(ctx, ns, lsetName, expectationPath(fixturePath, "status-right-origin.yaml"))
	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists-right-origin.yaml")))
	s.ExpectCertificatesLoaded(ctx,
		s.YamlToCertificates(path.Join(fixturePath, "expectations", "certificates-entry.yaml")))
	s.ExpectHTTPSEcho(8443, "http-echo", "ls-wrong-origin.haproxy", "ls-wrong-origin.haproxy", "/", http.StatusOK)
}

// Test_9_TLS_Grant_Revoked is case 7 backwards: the grant is there from the start, and
// removing it has to take the entry's certificate back out of the shared frontend's
// crt-list. That removal is a different path from never having been permitted -- an
// existing crt-list is rewritten, rather than one never written -- and it is what a revoked
// grant owes the data plane.
//
// The Gateway's own listener must keep serving the port throughout: losing a contribution
// is not losing the frontend.
func (s *ListenerSetSuite) Test_9_TLS_Grant_Revoked() {
	fixtureDir := "9-tls-grant-revoked"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtureDir)
	inTestNamespace := []string{"gatewayclass.yaml", "gateway.yaml", "listenerset.yaml", "route.yaml", "http-echo.yaml", "offload-secret.yaml"}
	s.CreateFixtures(fixturePath, inTestNamespace)
	defer s.CleanupFixtures(fixturePath, inTestNamespace)

	ctx := s.IntTest().Ctx
	ns := s.IntTest().Namespace
	frontend := "https_9090"
	lsetName := "listenerset-grant-revoked"

	s.CreateFixturesInNamespace(fixturePath, secretNamespace, []string{"ls-grant-cert.yaml"})
	defer s.CleanupFixturesInNamespace(fixturePath, secretNamespace, []string{"ls-grant-cert.yaml"})

	// Permitted from the start: the entry is programmed, and the one crt-list of the shared
	// port holds both certificates.
	grant := s.listenerSetCertificateGrant("allow-listener-set-cert", "ListenerSet", "ls-grant-cert")
	s.Require().NoError(utils.CreateRuntimeObject(ctx, s.IntTest().Client, grant, true))

	s.ExpectListenerSetStatus(ctx, ns, lsetName, expectationPath(fixturePath, "status-permitted.yaml"))
	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists-permitted.yaml")))
	s.ExpectCertificatesLoaded(ctx,
		s.YamlToCertificates(path.Join(fixturePath, "expectations", "certificates-entry.yaml")))
	s.ExpectHTTPSEcho(9090, "http-echo", "ls-revoked-tls.haproxy", "ls-revoked-tls.haproxy", "/", http.StatusOK)

	// Revoked: the reference stops resolving, the entry is no longer servable, and the
	// certificate it brought leaves the crt-list while the Gateway's own stays. A failure
	// before this point leaves the grant behind; the suite's own teardown deletes the
	// namespace it lives in.
	s.Require().NoError(utils.DeleteRuntimeObject(ctx, s.IntTest().Client, grant, false))

	s.ExpectListenerSetStatus(ctx, ns, lsetName, expectationPath(fixturePath, "status-revoked.yaml"))
	s.ExpectCrtList(ctx, frontend,
		s.YamlToCrtList(frontend, path.Join(fixturePath, "expectations", "crtlists-revoked.yaml")))
	s.ExpectHTTPSEcho(9090, "http-echo", "ls-revoked-tls.haproxy", "ls-revoked-tls.haproxy", "/", http.StatusNotFound)
}
