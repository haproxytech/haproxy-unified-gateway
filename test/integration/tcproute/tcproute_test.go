package tcproute

import (
	"io"
	"net"
	"path"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
)

// Adding TCPRouteBasicTestSuite to allow running the test directly
type TCPRouteBasicTestSuite struct {
	TCPRouteSuite
}

func TestTCPRouteBasicTestSuite(t *testing.T) {
	suite.Run(t, new(TCPRouteBasicTestSuite))
}

// startTCPEchoBackend publishes a local TCP echo backend for the fixture's
// Service. A TCPRoute forwards raw bytes, so the backend neither speaks HTTP
// nor terminates TLS.
func (s *TCPRouteBasicTestSuite) startTCPEchoBackend(portNames ...string) {
	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		PortNames:   portNames,
		TCPHandler: func(conn net.Conn) {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		},
	})
}

func (s *TCPRouteBasicTestSuite) Test_TCPRoute_Basic() {
	fixtureDirPath := utils.GetCRDFixturePath()

	fixturePath := path.Join(fixtureDirPath, "tcp")
	s.CreateFixtures(fixturePath, nil)
	mapFilePath := "hug_tcp_31444"
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{mapFilePath})
	s.startTCPEchoBackend("https")

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions-route.yaml")
	expectedConditions := s.YamlToRouteConditions(expectedCondPath)

	tcpRouteName := "tcproute"
	s.expectConditionsRouteUpdated(s.IntTest().Ctx, s.IntTest().Namespace, tcpRouteName, expectedConditions)

	// Check AttachedRoutes on Gateway status
	s.ExpectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "tcp-gateway", "tcp", 1)

	// Check Maps
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents(mapFilePath, expectedMapsPath)

	// Real traffic: the listener forwards raw bytes to the Service's https port.
	s.ExpectTCP(31444, []byte("ping"))
}

// Test_TCPRoute_PortClaimAcrossGateways verifies that a TCP port stays with the
// first Gateway listening on it. A second Gateway on the same port is refused
// for its conflicting listener and its route, although older, does not take the
// port.
func (s *TCPRouteBasicTestSuite) Test_TCPRoute_PortClaimAcrossGateways() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "port-claim")
	mapFile := "hug_tcp_31444/tcp_route.map"
	portKey := utils.SubstitutePortsInString("tcp_31444", s.IntTest().PortMap)
	expectPortKept := func() {
		s.ExpectMapEntryMentions(mapFile, portKey, []string{"_http-echo_443_"}, []string{"_http-echo_80_"})
	}

	// The other tenant's route is created first, so it is the older route.
	s.CreateFixtures(fixturePath, []string{"gatewayclass.yaml", "http-echo.yaml", "early-route.yaml"})
	s.CreateFixtures(fixturePath, []string{"gateway.yaml", "tcproute.yaml"})
	defer s.CleanupFixturesCheckMapFiles(fixturePath, nil, []string{"hug_tcp_31444"})
	s.startTCPEchoBackend("http", "https")
	expectPortKept()
	s.ExpectTCP(31444, []byte("early"))

	s.CreateFixtures(fixturePath, []string{"late-gateway.yaml"})
	s.expectAllListenersConflicting("tcp-gateway-late")
	expectPortKept()
	// The port still belongs to the first Gateway, so traffic still reaches the
	// backend its route names.
	s.ExpectTCP(31444, []byte("late"))
	s.ExpectAttachedRoute(s.IntTest().Ctx, s.IntTest().Namespace, "tcp-gateway", "tcp", 1)
}
