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

package gatewaytlsmultiple

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"path"
	"testing"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
)

func TestGatewayTLSMultipleTestSuite(t *testing.T) {
	suite.Run(t, new(GatewayTLSMultipleSuite))
}

func (s *GatewayTLSMultipleSuite) Test_Gateway_TLS_multiple_same_namespace_ok() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "tls_multiple"

	fixturePath := path.Join(fixtureDirPath, fixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "okmultiple", "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// Check certificates
	s.ExpectCertificates(s.IntTest().Ctx, s.YamlToCertificates(path.Join(expectationsPath, "certificates.yaml")))

	// Check crt-list
	s.ExpectCrtLists(s.IntTest().Ctx, s.YamlToCrtLists(path.Join(expectationsPath, "crtlists.yaml")))

	frontendsExpectationsPath := path.Join(expectationsPath, "frontends")
	expectedFrontends := []string{"hug_http_8080", "hug_https_8443"}
	s.ExpectFrontends(s.IntTest().Ctx, frontendsExpectationsPath, expectedFrontends)

	// Check Maps
	mapFileRelativePath := "hug_http_8080"
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	mapFileRelativePath = "hug_https_8443"
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)
}

// Two Secrets share this Gateway listener. An extra pair must not replace
// either canonical PEM, even when the member is removed without editing the Gateway.
func (s *GatewayTLSMultipleSuite) Test_Gateway_TLS_bundle_member_lifecycle() {
	test := s.IntTest()
	fixture := path.Join(utils.GetCRDFixturePath(), "tls_multiple")
	expectations := path.Join(fixture, "okmultiple", "expectations")
	const frontend = "https_8443"
	paths := s.YamlToCrtList(frontend, path.Join(expectations, "crtlists.yaml"))
	s.Require().Len(paths, 2)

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

	manifests := []string{"gatewayclass.yaml", "offload-secret.yaml", "gateway.yaml"}
	s.CreateFixtures(fixture, manifests)
	defer s.CleanupFixtures(fixture, manifests)

	member := paths[1] + ".ecdsa"
	s.ExpectCrtList(test.Ctx, frontend, append(paths, member))
	expected := s.YamlToCertificates(path.Join(expectations, "certificates.yaml"))
	s.ExpectCertificatesLoaded(test.Ctx, expected)
	s.ExpectCertificateLoaded(test.Ctx, member, "/CN=offload2.haproxy")

	delete(secret.Data, "ecdsa.crt")
	delete(secret.Data, "ecdsa.key")
	s.Require().NoError(test.Client.Update(test.Ctx, secret))
	s.ExpectCrtList(test.Ctx, frontend, paths)
	s.ExpectCertificates(test.Ctx, expected)
	s.WaitForApplyIdle()
	s.Require().NoFileExists(member)
	// This fixture has no routes: a 404 confirms the TLS handshake succeeded.
	for _, host := range []string{"offload.haproxy", "offload2.haproxy"} {
		s.ExpectHTTPSEcho(8443, "", host, host, "/", http.StatusNotFound)
	}
}
