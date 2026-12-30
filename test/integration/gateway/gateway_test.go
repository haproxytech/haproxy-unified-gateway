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

package gateway

import (
	"fmt"
	"path"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Adding GatewayTestSuite, just to be able to debug directly
type GatewayTestSuite struct {
	GatewaySuite
}

func TestGatewayTestSuite(t *testing.T) {
	suite.Run(t, new(GatewayTestSuite))
}

func (s *GatewayTestSuite) Test_Gateway_InvalidRef() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "invalidRef"

	fixturePath := path.Join(fixtureDirPath, fixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// Check Maps
	mapFileRelativePath := "hug_" + s.IntTest().Namespace + "_gateway_http"
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)
}

func (s *GatewayTestSuite) Test_Gateway_InvalidHTTPS() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "invalidHTTPS"

	fixturePath := path.Join(fixtureDirPath, fixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// Check Maps
	mapFileRelativePath := "hug_" + s.IntTest().Namespace + "_gateway_http"
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)
}

func (s *GatewayTestSuite) Test_Gateway_validRef() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "validRef"

	fixturePath := path.Join(fixtureDirPath, fixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// Expected Conditions
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// Check Maps
	mapFileRelativePath := "hug_" + s.IntTest().Namespace + "_gateway_http"
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)
}

func (s *GatewayTestSuite) Test_Gateway_conflict_at_least_1_listener_ok() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "conflict"
	subFixtureDir := "at_least_1_valid"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, subFixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// Expected Conditions: Gateway
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions-gateway.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses-gateway.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// Expected Conditions: Gateway2
	expectedCondPath = path.Join(expectationsPath, "conditions-gateway2.yaml")
	expectedConditions = s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath = path.Join(expectationsPath, "listener_statuses-gateway2.yaml")
	expectedListenerStatuses = s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName = "gateway2"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// haproxy.cfg Frontends
	frontendsExpectationsPath := path.Join(expectationsPath, "frontends")
	expectedFrontends := []string{"hug_http_8080", "hug_http_8081", "hug_http_9090"}
	s.ExpectFrontends(s.IntTest().Ctx, frontendsExpectationsPath, expectedFrontends)

	// Check Maps
	mapFileRelativePath := "hug_http_8080"
	expectedMapsPath := path.Join(expectationsPath, "maps")
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	mapFileRelativePath = "hug_http_8081"
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)

	mapFileRelativePath = "hug_http_9090"
	s.ExpectMapContents(mapFileRelativePath, expectedMapsPath)
}

func (s *GatewayTestSuite) Test_Gateway_conflict_empty_hostname_no_conflict() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "conflict"
	subFixtureDir := "empty_hostname"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, subFixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// An empty hostname (catch-all) must not conflict with a specific hostname on the same port.
	// Both listeners should be accepted.
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions-gateway.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses-gateway.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)
}

func (s *GatewayTestSuite) Test_Gateway_conflict_0_listener_ok() {
	fixtureDirPath := utils.GetCRDFixturePath()
	fixtureDir := "conflict"
	subFixtureDir := "0_valid"

	fixturePath := path.Join(fixtureDirPath, fixtureDir, subFixtureDir)
	s.CreateFixtures(fixturePath, nil)
	defer s.CleanupFixtures(fixturePath, nil)

	// Expected Conditions: Gateway
	expectationsPath := path.Join(fixturePath, "expectations")
	expectedCondPath := path.Join(expectationsPath, "conditions-gateway.yaml")
	expectedConditions := s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath := path.Join(expectationsPath, "listener_statuses-gateway.yaml")
	expectedListenerStatuses := s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName := "gateway"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// Expected Conditions: Gateway2
	expectedCondPath = path.Join(expectationsPath, "conditions-gateway2.yaml")
	expectedConditions = s.YamlToConditions(expectedCondPath)
	expectedListenerStatusesPath = path.Join(expectationsPath, "listener_statuses-gateway2.yaml")
	expectedListenerStatuses = s.YamlToListenerStatuses(expectedListenerStatusesPath)

	gwName = "gateway2"
	s.ExpectGatewayStatus(s.IntTest().Ctx, s.IntTest().Namespace, gwName, expectedConditions, expectedListenerStatuses)

	// haproxy.cfg Frontends
	frontendsExpectationsPath := path.Join(expectationsPath, "frontends")
	expectedFrontends := []string{}
	s.ExpectFrontends(s.IntTest().Ctx, frontendsExpectationsPath, expectedFrontends)
}

// A listener on a new port must be published on the HUG Service before the
// Gateway reports that listener Programmed. The first Service fixture makes the
// listener port collide with the reserved stat port, so publication is blocked
// deterministically until hug-service-fixed.yaml updates the Service.
func (s *GatewayTestSuite) Test_Gateway_ListenerPortPublishedOnService() {
	fixturePath := path.Join(utils.GetCRDFixturePath(), "port_publication")
	initialManifests := []string{"gatewayclass.yaml", "gateway.yaml", "hug-service.yaml"}
	s.CreateFixtures(fixturePath, initialManifests)
	defer s.CleanupFixtures(fixturePath, initialManifests)

	ctx := s.IntTest().Ctx
	svcKey := types.NamespacedName{Namespace: s.IntTest().Namespace, Name: "hug-controller"}
	expectedPort := int32(s.IntTest().PortMap[8080])
	waitServicePorts := func(expected []struct {
		name   string
		port   int32
		target int32
	}, msg string,
	) {
		ok := utils.WaitFor(ctx, time.Second, 30*time.Second, func() bool {
			svc := &corev1.Service{}
			if err := s.IntTest().Client.Get(ctx, svcKey, svc); err != nil {
				return false
			}
			if len(svc.Spec.Ports) != len(expected) {
				return false
			}
			for i, want := range expected {
				got := svc.Spec.Ports[i]
				if got.Name != want.name || got.Port != want.port || got.TargetPort.IntValue() != int(want.target) {
					return false
				}
			}
			return true
		})
		s.Require().True(ok, msg)
	}

	expectationsPath := path.Join(fixturePath, "expectations")
	expectedConditions := s.YamlToConditions(path.Join(expectationsPath, "conditions.yaml"))

	// Publication is blocked: the Service keeps its reserved stat port on the
	// listener port and the listener reports PortNotPublished.
	waitServicePorts([]struct {
		name   string
		port   int32
		target int32
	}{
		{name: "stat", port: expectedPort, target: 31024},
		{name: "metrics", port: 31060, target: 31060},
	}, "the blocked HUG Service must keep its reserved stat port")
	blockedStatuses := s.YamlToListenerStatuses(path.Join(expectationsPath, "listener_statuses-blocked.yaml"))
	s.ExpectGatewayStatus(ctx, s.IntTest().Namespace, "gateway", expectedConditions, blockedStatuses)

	// Fix the Service: the controller publishes the listener port and the
	// listener becomes Programmed.
	s.CreateFixtures(fixturePath, []string{"hug-service-fixed.yaml"})
	waitServicePorts([]struct {
		name   string
		port   int32
		target int32
	}{
		{name: "stat", port: 31024, target: 31024},
		{name: "metrics", port: 31060, target: 31060},
		{name: fmt.Sprintf("http-%d", expectedPort), port: expectedPort, target: expectedPort},
	}, "the fixed HUG Service must carry reserved ports plus the listener port")
	successStatuses := s.YamlToListenerStatuses(path.Join(expectationsPath, "listener_statuses.yaml"))
	s.ExpectGatewayStatus(ctx, s.IntTest().Namespace, "gateway", expectedConditions, successStatuses)
}
