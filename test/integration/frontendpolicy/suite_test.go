// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package frontendpolicy

import (
	"net/http"
	"path"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
)

const (
	// policyNamespace holds the Frontend, FrontendPolicy and HugConf resources.
	policyNamespace = "test"
	// templatedHTTPPort is the template port the Gateways listen on; the harness
	// maps it to a per-run port in manifests and requests.
	//
	// The fixtures that must name the suite's own namespace do so literally
	// ("e2e-tests-frontendpolicy"): namespaces are not substituted in
	// expectations or manifests (see test/integration/README.md).
	templatedHTTPPort = 31081
)

type FrontendPolicySuite struct {
	base.BaseSuite
	client           *httpclient.Client
	resourcesStopped bool
}

func TestFrontendPolicySuite(t *testing.T) {
	tests := new(FrontendPolicySuite)
	// testify does not guarantee TearDownSuite after a setup panic. Register a
	// fallback before starting either control plane or proxy, so a failed setup
	// cannot leave the resources this suite started behind.
	t.Cleanup(func() {
		if tests.resourcesStopped {
			return
		}
		environment := tests.IntTest()
		if environment.TestEnv != nil {
			_ = environment.TestEnv.Stop()
		}
		if environment.PIDFilePath != "" {
			environment.StopHaproxy(t)
		}
	})
	suite.Run(t, tests)
}

func (s *FrontendPolicySuite) SetupSuite() {
	s.BaseSuite.SetupSuite("", 0)
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, &corev1.Namespace{Name: policyNamespace}))
	s.CreateFixtures(path.Join(utils.GetCRDFixturePath(), "1-attachments"), nil)
	s.client = s.NewHTTPClient(templatedHTTPPort)
}

func (s *FrontendPolicySuite) TearDownSuite() {
	s.BaseSuite.TearDownSuite()
	s.resourcesStopped = true
}

// applyPolicyFixtures applies manifests to the policy namespace ("test"), where
// the Frontend, FrontendPolicy and HugConf resources live.
func (s *FrontendPolicySuite) applyPolicyFixtures(fixtures string, names ...string) {
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.CreateFixturesInNamespace(fixturePath, policyNamespace, names)
}

// applyClusterFixtures applies manifests to the suite's namespace: the
// Gateways, ListenerSets and HTTPRoutes that the policy targets.
func (s *FrontendPolicySuite) applyClusterFixtures(fixtures string, names ...string) {
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.CreateFixtures(fixturePath, names)
}

// cleanupPolicyFixtures deletes the named manifests from the policy namespace.
func (s *FrontendPolicySuite) cleanupPolicyFixtures(fixtures string, names ...string) {
	s.CleanupFixturesInNamespace(path.Join(utils.GetCRDFixturePath(), fixtures), policyNamespace, names)
}

// expectationPath names one expectation file of a fixture directory.
func expectationPath(fixtures, name string) string {
	return path.Join(utils.GetCRDFixturePath(), fixtures, "expectations", name)
}

// expectPolicyResponse asserts what the shared HTTP frontend answers for host.
// An empty policyHeader means the response must not carry the header a Frontend
// CR sets through its after-response rules.
func (s *FrontendPolicySuite) expectPolicyResponse(host string, wantStatus int, wantHeader string) {
	want := httpclient.Expectation{
		Status: wantStatus,
		Check: func(response httpclient.Response) bool {
			return response.Header.Get("X-Frontend-Policy") == wantHeader
		},
	}
	s.ExpectHTTP(s.client, httpclient.Request{Method: http.MethodGet, Host: host, Path: "/"}, want)
}
