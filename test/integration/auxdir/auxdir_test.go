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

package auxdir

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	timeout  = 15 * time.Second
	interval = time.Second
)

// The aux directory is a second configuration source at runtime, so the
// validation must load it too. A broken file there must refuse the commit while
// the previous configuration keeps serving, and the apply must converge once
// the file is fixed.
func (s *AuxDirSuite) Test_AuxDirectoryIsValidatedAndTheRunningConfigKept() {
	fixturePath := filepath.Join(utils.GetCRDFixturePath(), "auxdir")
	initial := []string{"gatewayclass.yaml", "gateway.yaml", "http-echo.yaml", "route1.yaml"}
	s.CreateFixtures(fixturePath, initial)
	defer s.CleanupFixtures(fixturePath, initial)

	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		Handler:     httpclient.Echo("http-echo"),
	})

	// The healthy configuration is applied and serving before the broken file
	// appears.
	s.Eventually(func() bool {
		condition := s.programmedCondition("gateway", "http")
		return condition != nil && condition.Status == metav1.ConditionTrue
	}, timeout, interval)
	s.ExpectHTTPEcho(8080, "http-echo", "example.haproxy", "/path1", 200)

	broken := filepath.Join(s.IntTest().AuxDir, "broken.cfg")
	s.Require().NoError(os.WriteFile(broken, []byte("this is not haproxy config\n"), 0o644))
	defer func() { _ = os.Remove(broken) }()

	// Adding a listener forces a frontend diff, so the next commit validates
	// the aux directory.
	s.CreateFixtures(fixturePath, []string{"gateway-second-listener.yaml"})

	s.Eventually(func() bool {
		condition := s.programmedCondition("gateway", "http")
		return condition != nil && condition.Status == metav1.ConditionFalse &&
			strings.Contains(condition.Message, "broken.cfg")
	}, timeout, interval, "the aux parse error must be reported on Programmed")

	// The commit was refused: the previous configuration is still serving.
	s.ExpectHTTPEcho(8080, "http-echo", "example.haproxy", "/path1", 200)

	// Removing the cause and producing a new diff resumes the failed set.
	s.Require().NoError(os.Remove(broken))
	secondRoute := []string{"route2.yaml"}
	s.CreateFixtures(fixturePath, secondRoute)
	defer s.CleanupFixtures(fixturePath, secondRoute)

	s.Eventually(func() bool {
		httpCondition := s.programmedCondition("gateway", "http")
		http2Condition := s.programmedCondition("gateway", "http2")
		return httpCondition != nil && httpCondition.Status == metav1.ConditionTrue &&
			http2Condition != nil && http2Condition.Status == metav1.ConditionTrue
	}, timeout, interval)

	s.ExpectHTTPEcho(8080, "http-echo", "example.haproxy", "/path1", 200)
	s.ExpectHTTPEcho(8081, "http-echo", "example.haproxy", "/path2", 200)
}

func (s *AuxDirSuite) programmedCondition(gatewayName, listenerName string) *metav1.Condition {
	gateway := &gatewayv1.Gateway{}
	if err := s.IntTest().Client.Get(
		s.IntTest().Ctx,
		types.NamespacedName{Namespace: s.IntTest().Namespace, Name: gatewayName},
		gateway,
	); err != nil {
		return nil
	}
	for _, listener := range gateway.Status.Listeners {
		if string(listener.Name) != listenerName {
			continue
		}
		for i := range listener.Conditions {
			if listener.Conditions[i].Type == string(gatewayv1.ListenerConditionProgrammed) {
				return &listener.Conditions[i]
			}
		}
	}
	return nil
}
