// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tree

import (
	"io"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/caps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/protocols"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// A listener refused because its port is unavailable to listeners must not reach
// the VirtualListener builder:
// that is what keeps it out of the generated frontends, and out of the HUG
// Service port list, which is built from the VirtualListeners alone. The
// neighbouring listener on an ordinary port must be served as usual, so one bad
// port cannot take the Gateway's other listeners with it.
func TestListenerOnUnavailablePortGetsNoVirtualListener(t *testing.T) {
	gwKey := types.NamespacedName{Namespace: "apps", Name: "gw"}
	gw := &gatewayv1.Gateway{
		Namespace: gwKey.Namespace, Name: gwKey.Name,
		Spec: gatewayv1.GatewaySpec{Listeners: []gatewayv1.Listener{
			{Name: "http", Port: 8080, Protocol: gatewayv1.HTTPProtocolType},
			{Name: "metrics", Port: 31060, Protocol: gatewayv1.HTTPProtocolType},
		}},
	}
	treeGw := &Gateway{K8sResource: gw, Valid: true}

	controllerStore := &ControllerStore{
		GateTree: NewGateTree(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	controllerStore.GateTree.Gateways[gwKey] = treeGw

	// The conflict table the builder iterates, with every listener in the
	// no-conflict state: only the port check is under test here.
	controllerStore.mapPort2Listeners = map[gatewayv1.PortNumber]listenerConflict{}
	portUnavailabilityReasons := mgmtports.UnavailabilityReasons{
		31060: "controller metrics endpoint (--controller-port)",
	}

	// Production order, reduced: construct, check, then build the frontends.
	treeGw.Listeners = map[string]*Listener{}
	for _, spec := range gw.Spec.Listeners {
		controllerStore.mapPort2Listeners[spec.Port] = listenerConflict{
			NewListenerKey(gw, spec): {protocol: protocols.ProtocolCategoryInsecure},
		}
		listener := &Listener{Owner: gwKey, K8sResource: spec, Conditions: make(generic.Conditions)}
		listener.resetChecks()
		listener.checkPort(caps.Static(1024, false), portUnavailabilityReasons)
		listener.BuildConditions(treeGw)
		treeGw.Listeners[string(spec.Name)] = listener
	}

	NewVirtualListenerBuilder(controllerStore).ComputeTreeUpdates()

	require.NotContains(t, controllerStore.GateTree.VirtualListeners, "http_31060",
		"a listener on the metrics port must not get a frontend")
	served, ok := controllerStore.GateTree.VirtualListeners["http_8080"]
	require.True(t, ok, "the listener on an ordinary port must still be served")
	require.Len(t, served.Listeners, 1)
	require.Equal(t, gatewayv1.SectionName("http"), served.Listeners[0].K8sResource.Name)
}
