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

package base

import (
	"fmt"
	"os"
	"strings"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
)

// SetupTest resets the per-case HTTP guard state.
func (b *BaseSuite) SetupTest() {
	b.routingApplied = false
	b.routingFixture = ""
	b.requestCalls = 0
	b.httpExemptReason = ""
}

// TearDownTest fails a case that applied a routing resource (HTTPRoute, Ingress,
// TLSRoute or TCPRoute) without making a real request. A case that is genuinely
// not about traffic must say so with ExemptHTTP, so the omission is a decision
// rather than a default.
func (b *BaseSuite) TearDownTest() {
	if b.httpExemptAllReason != "" || b.httpExemptReason != "" || !b.routingApplied || b.requestCalls > 0 {
		return
	}
	if reportPath := os.Getenv("HUG_HTTP_GUARD_REPORT"); reportPath != "" {
		if f, err := os.OpenFile(reportPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = fmt.Fprintln(f, b.T().Name())
			_ = f.Close()
		}
	}
	if os.Getenv("HUG_HTTP_GUARD") == "report" {
		_, _ = fmt.Fprintf(os.Stderr, "HTTP_GUARD_VIOLATION %s fixture=%s\n", b.T().Name(), b.routingFixture)
		return
	}
	b.T().Errorf("case applied %s but made no real request; add s.ExpectHTTP(...)/s.ExpectTCP(...) or call s.ExemptHTTP(\"reason\")", b.routingFixture)
}

// ExemptHTTP records why this case cannot or need not make a real request.
func (b *BaseSuite) ExemptHTTP(reason string) {
	if strings.TrimSpace(reason) == "" {
		b.T().Fatal("ExemptHTTP requires a reason")
	}
	b.httpExemptReason = reason
}

// ExemptHTTPAll exempts every case of a suite that is not about traffic (for
// example a suite asserting only Gateway status and configuration).
func (b *BaseSuite) ExemptHTTPAll(reason string) {
	if strings.TrimSpace(reason) == "" {
		b.T().Fatal("ExemptHTTPAll requires a reason")
	}
	b.httpExemptAllReason = reason
}

// RecordRequest marks that the case made a real request, on whatever protocol.
// A driver that fires requests outside ExpectHTTP/TCP calls it once from the
// test goroutine after the requests have been made.
func (b *BaseSuite) RecordRequest() {
	b.requestCalls++
}

// MarkRoutingFixture records that a fixture's manifests declare routing
// resources, for a suite that applies them outside CreateFixtures, such as one
// that creates them concurrently.
func (b *BaseSuite) MarkRoutingFixture(fixturePath string, manifestNames []string) {
	declares, err := utils.ManifestDeclaresAnyKind(fixturePath, manifestNames, "HTTPRoute", "Ingress", "TLSRoute", "TCPRoute")
	b.Require().NoError(err)
	if !declares {
		return
	}
	b.routingApplied = true
	if b.routingFixture == "" {
		b.routingFixture = fixturePath
	}
}
