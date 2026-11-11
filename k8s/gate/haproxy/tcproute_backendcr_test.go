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
package haproxy

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// TCPRoute rules carry no filters, so the route-level ExtensionRef mechanism is
// unavailable: the Service-level annotation is the only way to attach a Backend
// CR. The TCP backend must merge it and stay in tcp mode.
func TestTCPRouteBackendMergesServiceBackendCR(t *testing.T) {
	svcNN := k8stypes.NamespacedName{Namespace: "team-a", Name: "tcp-echo"}
	crNN := k8stypes.NamespacedName{Namespace: "team-a", Name: "tcp-tuning"}
	tuning := &v3.Backend{
		Namespace: crNN.Namespace, Name: crNN.Name,
	}
	tuning.Spec.ServerTimeout = new(int64(120000))
	tuning.Spec.Balance = &models.Balance{Algorithm: new("leastconn")}

	mgr := serviceCRMgr(
		map[k8stypes.NamespacedName]*apiv1.Service{svcNN: annotatedService("team-a", "tcp-echo", "tcp-tuning")},
		map[k8stypes.NamespacedName]*v3.Backend{crNN: tuning},
	)
	mgr.params.LinkID = "hug"
	mgr.params.DefaultsSectionName = "haproxytech"

	ref := gatewayv1.HTTPBackendRef{
		Name: "tcp-echo",
		Port: new(gatewayv1.PortNumber(443)),
	}
	be, err := mgr.newBackend("hug_team-a_tcp-echo_443_", metadata.MetaData{}, ref, nil, "",
		nil, nil, "team-a", false, false)
	require.NoError(t, err)

	require.Equal(t, "tcp", be.Mode)
	require.NotNil(t, be.ServerTimeout)
	require.Equal(t, int64(120000), *be.ServerTimeout)
	require.NotNil(t, be.Balance)
	require.NotNil(t, be.Balance.Algorithm)
	require.Equal(t, "leastconn", *be.Balance.Algorithm)
	// HTTP-only options must not appear on a TCP backend.
	require.Nil(t, be.Forwardfor)
}

// The route's backendRef must reach the backend builder, since that is what
// resolves the annotated Service.
func TestTCPRouteBackendsCarryServiceBackendRef(t *testing.T) {
	mgr := newTestBackendMgr(nil, nil)
	mgr.backendOwners = NewBackendOwners()
	mgr.backendsImpactedInCycle = BackendsImpactedInCycle{
		Upserted:     map[string]map[client.ObjectKey]BackendImpactedInCycle{},
		Deleted:      map[string]struct{}{},
		Unreferenced: map[string]struct{}{},
	}
	mgr.params.LinkID = "hug"
	mgr.params.BackendNameTemplate = "{{ .LINK_ID }}_{{ .SERVICE_NAMESPACE }}_{{ .SERVICE_NAME }}_{{ .SERVICE_PORT }}_{{ .FILTER_HASH }}"

	route := tcpRouteForTest("route", metav1.Now().Time,
		tcpRouteRuleForTest([]gatewayv1.BackendRef{tcpBackendRef(t, "tcp-echo", 1)}, nil))
	routeKey := k8stypes.NamespacedName{Namespace: "ns", Name: "route"}
	require.NoError(t, mgr.upsertTCPRouteBackends(routeKey, route))

	beName := tcpSvcBackendName(t, mgr, "tcp-echo")
	impacted, ok := mgr.backendsImpactedInCycle.Upserted[beName][routeKey]
	require.True(t, ok)
	require.Equal(t, "tcp-echo", string(impacted.BackendRef.Name))
	require.NotNil(t, impacted.BackendRef.Port)
	require.Equal(t, int32(8080), int32(*impacted.BackendRef.Port))
}
