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
	"path"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
)

const (
	policyNamespace  = "test"
	conditionTimeout = 30 * time.Second
	pollInterval     = 100 * time.Millisecond
)

type FrontendPolicySuite struct {
	base.BaseSuite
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
	s.createFrontend("primary", 200, 17001)
	s.createFrontend("alternative", 203, 17003)
	s.createPolicy("selected",
		s.rule("first", "Gateway", "gateway-a", "http", "primary"),
		s.rule("second", "Gateway", "gateway-b", "http", "alternative"))
}

func (s *FrontendPolicySuite) TearDownSuite() {
	s.BaseSuite.TearDownSuite()
	s.resourcesStopped = true
}
