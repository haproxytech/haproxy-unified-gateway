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

package httproute

import (
	"context"
	"net/http"
	"slices"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"

	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

type HTTPRouteSuite struct {
	base.BaseSuite
}

// hugConfNamespace is where the controller under test watches its HugConf.
const hugConfNamespace = "test"

// routeHost is the hostname every fixture route matches.
const routeHost = "example.haproxy"

func (s *HTTPRouteSuite) SetupSuite() {
	s.BaseSuite.SetupSuite("", 0)

	err := utils.CreateRuntimeObject(s.IntTest().Ctx, s.IntTest().Client, &v1.Namespace{
		Name: hugConfNamespace,
	}, true)
	s.Require().NoError(err)
}

func (s *HTTPRouteSuite) TearDownSuite() {
	_ = utils.DeleteRuntimeObject(s.IntTest().Ctx, s.IntTest().Client, &v1.Namespace{
		Name: hugConfNamespace,
	}, false)
	s.BaseSuite.TearDownSuite()
}

func (s *HTTPRouteSuite) expectConditionsUpdated(ctx context.Context, namespace, name string, expectedConditions rc.RouteConditions) {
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

func (s *HTTPRouteSuite) expectAttachedRoute(ctx context.Context, namespace, gwName, listenerName string, expectNbAttachedRoutes int32) {
	gw := &gatewayv1.Gateway{}
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		if err := s.IntTest().Client.Get(
			s.IntTest().Ctx,
			types.NamespacedName{Name: gwName, Namespace: namespace}, gw,
		); err != nil {
			return false
		}

		for _, listenerStatus := range gw.Status.Listeners {
			if string(listenerStatus.Name) == listenerName {
				return listenerStatus.AttachedRoutes == expectNbAttachedRoutes
			}
		}

		return false
	}) {
		s.T().Fatal("AttachedRoutes not correct")
	}
}

// startEchoBackends publishes a local backend for each named Service, so the
// route under test reaches a server that names itself in the response.
func (s *HTTPRouteTestSuite) startEchoBackends(names ...string) {
	for _, name := range names {
		s.StartLocalBackend(httpclient.LocalBackendOpts{
			ServiceName: name,
			Handler:     httpclient.Echo(name),
		})
	}
}

// echoFromAny matches a 200 that reached one of the named backends for host at
// path. A weighted rule distributes between backends, so any of them is valid.
func echoFromAny(host, path string, backends ...string) httpclient.Expectation {
	return httpclient.Expectation{
		Status: http.StatusOK,
		Check: func(r httpclient.Response) bool {
			var got httpclient.EchoResponse
			return r.JSON(&got) == nil &&
				slices.Contains(backends, got.Backend) &&
				got.Host == host &&
				got.Path == path
		},
	}
}
