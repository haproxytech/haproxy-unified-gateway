package tlsroute

import (
	"context"
	"testing"
	"time"

	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	timeout  = time.Second * 30
	interval = time.Second * 1
)

type TLSRouteSuite struct {
	base.BaseSuite
}

func TestTLSRouteSuite(t *testing.T) {
	suite.Run(t, new(TLSRouteSuite))
}

func (s *TLSRouteSuite) SetupSuite() {
	s.BaseSuite.SetupSuite("", 0)
}

func (s *TLSRouteSuite) TearDownSuite() {
	s.BaseSuite.TearDownSuite()
}

func (s *TLSRouteSuite) expectConditionsRouteUpdated(ctx context.Context, namespace, name string, expectedConditions rc.RouteConditions) {
	route := &gatewayv1.TLSRoute{}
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

func (s *TLSRouteSuite) expectAttachedRoute(ctx context.Context, namespace, gwName, listenerName string, expectNbAttachedRoutes int32) {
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
