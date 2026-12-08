// Copyright 2019 HAProxy Technologies LLC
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

package httprouteisolationwithintersection

import (
	"context"
	"net/http"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"

	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	timeout  = time.Second * 30
	interval = time.Second * 1
)

type HTTPRouteIsolationSuite struct {
	base.BaseSuite
	client *httpclient.Client
}

func (s *HTTPRouteIsolationSuite) SetupSuite() {
	s.BaseSuite.SetupSuite("", 0)
	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		Handler:     httpclient.Echo("http-echo"),
	})
	s.client = s.NewHTTPClient(8080)
}

func (s *HTTPRouteIsolationSuite) TearDownSuite() {
	s.BaseSuite.TearDownSuite()
}

func (s *HTTPRouteIsolationSuite) expectConditionsUpdated(ctx context.Context, namespace, name string, expectedConditions rc.RouteConditions) {
	route := &gatewayv1.HTTPRoute{}
	var gotConditions rc.RouteConditions
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		if err := s.IntTest().Client.Get(
			s.IntTest().Ctx,
			types.NamespacedName{Name: name, Namespace: namespace}, route,
		); err != nil {
			return false
		}

		gotConditions = rc.NewRouteConditionsFromV1RouteConditions(route.Status.Parents, base.TestControllerName)

		res := gotConditions.Equal(expectedConditions)

		return res
	}) {
		s.T().Fatalf("conditions not correct,\nGot %+v\nExpected %+v\n", gotConditions, expectedConditions)
	}
}

func (s *HTTPRouteIsolationSuite) expectEcho(backend, host, path string) {
	s.ExpectHTTP(s.client, httpclient.Request{Method: http.MethodGet, Host: host, Path: path},
		httpclient.Expectation{Status: http.StatusOK, Check: func(r httpclient.Response) bool {
			var got httpclient.EchoResponse
			return r.JSON(&got) == nil &&
				got.Backend == backend &&
				got.Host == host &&
				got.Path == path
		}})
}

func (s *HTTPRouteIsolationSuite) expectNotFound(host, path string) {
	s.ExpectHTTP(s.client, httpclient.Request{Method: http.MethodGet, Host: host, Path: path},
		httpclient.Expectation{Status: http.StatusNotFound})
}
