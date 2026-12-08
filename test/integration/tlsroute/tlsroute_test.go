package tlsroute

import (
	"net/http"
	"path"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
)

// Adding TLSRouteSslPassthroughTestSuite to allow running the test directly
type TLSRouteSslPassthroughTestSuite struct {
	TLSRouteSuite
}

func TestTLSRouteSslPassthroughTestSuite(t *testing.T) {
	suite.Run(t, new(TLSRouteSslPassthroughTestSuite))
}

func (s *TLSRouteSslPassthroughTestSuite) Test_TLSRoute_SSL_Passthrough() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "sslpassthrough")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_tls_31445"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})

	// Passthrough hands the TLS session to the backend, so the local backend
	// terminates it with a certificate of its own. It publishes the Service's
	// "https" port, which is the port the route's backendRef names.
	tlsConfig, err := httpclient.SelfSignedTLSConfig("example.local")
	s.Require().NoError(err)
	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		PortName:    "https",
		TLSConfig:   tlsConfig,
		Handler:     httpclient.Echo("http-echo"),
	})

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions-route.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	tlsRouteName := "tlsroute"
	s.expectConditionsRouteUpdated(s.IntTest().Ctx, s.IntTest().Namespace, tlsRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.expectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "tls-gateway", "tls", 1)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectListenerRouteMapContents(expectedMapsPath)
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// Real traffic: the SNI selects the route, HAProxy passes the TLS session
	// through, and the backend answers over its own certificate.
	s.ExpectHTTPSEcho(31445, "http-echo", "example.local", "example.local", "/", http.StatusOK)
}
