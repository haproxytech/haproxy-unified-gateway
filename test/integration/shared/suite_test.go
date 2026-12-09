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

// Package shared exercises several Gateways and routes living at once in one
// data plane: listeners on the same port are merged, routes from different
// namespaces share frontends and maps, and deployments and updates overlap.
// It is the integration counterpart of the conformance shared mode, where the
// same conditions exposed cross-object bugs that per-case suites never see.
package shared

import (
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/stretchr/testify/suite"
)

const (
	nsAlpha = "shared-alpha"
	nsBeta  = "shared-beta"
	nsGamma = "shared-gamma"
	nsDelta = "shared-delta"
)

var extraNamespaces = []string{nsAlpha, nsBeta, nsGamma, nsDelta}

type SharedSuite struct {
	base.BaseSuite
}

func (s *SharedSuite) SetupSuite() {
	s.BaseSuite.SetupSuite("", 0, func(t *base.IntTest) {
		t.ExtraNamespaces = extraNamespaces
		// The conformance shared run sets it on the controller; without it the
		// backendless-rule family answers 404 instead of the spec's 500.
		t.GWAPICompat = true
	})
	s.CreateFixtures("manifests/common", nil)
}

func (s *SharedSuite) TearDownSuite() {
	s.CleanupFixtures("manifests/common", nil)
	s.BaseSuite.TearDownSuite()
}

func TestSharedSuite(t *testing.T) {
	suite.Run(t, new(SharedSuite))
}
