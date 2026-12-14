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
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/protocols"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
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
		ClusterStore: store.NewClusterStore(),
		GateTree:     NewGateTree(),
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	controllerStore.GateTree.Gateways[gwKey] = treeGw

	// The conflict table the builder iterates, with every listener in the
	// no-conflict state: only the port check is under test here.
	controllerStore.conflictsByPort = map[gatewayv1.PortNumber]conflictsByListener{
		8080:  {gatewayListenerKey(gwKey, "http"): conflictKinds(0)},
		31060: {gatewayListenerKey(gwKey, "metrics"): conflictKinds(0)},
	}
	controllerStore.protocolCategoryByPort = map[gatewayv1.PortNumber]protocols.ProtocolCategory{
		8080:  protocols.ProtocolCategoryInsecure,
		31060: protocols.ProtocolCategoryInsecure,
	}

	// Production order, reduced: construct, check, then build the frontends.
	treeGw.constructOwnListeners()
	portUnavailabilityReasons := mgmtports.UnavailabilityReasons{
		31060: "controller metrics endpoint (--controller-port)",
	}
	for _, listener := range treeGw.Listeners {
		listener.resetChecks()
		listener.checkRouteGroupKind(nil, gateManagedRouteGroupKindsByProtocol)
		listener.checkProtocol(gateManagedRouteGroupKindsByProtocol)
		listener.checkPort(caps.Static(1024, false), portUnavailabilityReasons)
		listener.BuildConditions(treeGw, listenerPreviousStatus{})
	}

	NewVirtualListenerBuilder(controllerStore).ComputeTreeUpdates()

	require.NotContains(t, controllerStore.GateTree.VirtualListeners, "http_31060",
		"a listener on the metrics port must not get a frontend")
	served, ok := controllerStore.GateTree.VirtualListeners["http_8080"]
	require.True(t, ok, "the listener on an ordinary port must still be served")
	require.Len(t, served.Listeners, 1)
	require.Equal(t, gatewayv1.SectionName("http"), served.Listeners[0].Name())
}
