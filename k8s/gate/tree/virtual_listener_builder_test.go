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
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/caps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// A listener refused on a management port is silent for a Gateway -- its status
// says why -- but not for the synthetic Ingress gateway, which has no object in
// the cluster to publish anything on. That one carries every Ingress, so it has
// to be recognised in the log, at a level that gets read, with the cause and how
// much traffic the refusal drops.
func TestLogSkippedListener(t *testing.T) {
	const refusedPort = 31060

	build := func(t *testing.T, gatewayForIngress bool, buf *bytes.Buffer, ingresses int) (*VirtualListenerBuilderImpl, *Listener) {
		t.Helper()
		gwName := "gw"
		if gatewayForIngress {
			gwName = "ing:gateway"
		}
		gwKey := types.NamespacedName{Namespace: "default", Name: gwName}
		gw := &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name,
			Spec: gatewayv1.GatewaySpec{Listeners: []gatewayv1.Listener{
				{Name: "http", Port: refusedPort, Protocol: gatewayv1.HTTPProtocolType},
			}},
		}
		treeGw := &Gateway{K8sResource: gw, Valid: true, GatewayForIngress: gatewayForIngress}

		builder := &VirtualListenerBuilderImpl{ControllerStore: &ControllerStore{
			ClusterStore: store.NewClusterStore(),
			GateTree:     NewGateTree(),
			Logger:       slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		}}
		builder.GateTree.Gateways[gwKey] = treeGw
		for i := range ingresses {
			key := types.NamespacedName{Namespace: "apps", Name: fmt.Sprintf("ing-%d", i)}
			// No ingressClassName: a classless Ingress is served by an instance
			// started without --ingress.class, which is what this store stands for.
			builder.ClusterStore.Ingresses[key] = &networkingv1.Ingress{
				Namespace: key.Namespace, Name: key.Name,
			}
		}

		treeGw.constructOwnListeners()
		listener := treeGw.Listeners[0]
		listener.resetChecks()
		listener.checkRouteGroupKind(nil, gateManagedRouteGroupKindsByProtocol)
		listener.checkProtocol(gateManagedRouteGroupKindsByProtocol)
		listener.checkPort(caps.Static(1024, false), mgmtports.UnavailabilityReasons{
			refusedPort: "this instance's controller metrics endpoint (--controller-port) holds it",
		})
		listener.BuildConditions(treeGw, listenerPreviousStatus{})
		require.False(t, listener.Valid, "the listener must be refused for this test to mean anything")
		return builder, listener
	}

	record := func(t *testing.T, buf *bytes.Buffer) map[string]any {
		t.Helper()
		line, err := buf.ReadBytes('\n')
		require.NoError(t, err, "nothing was logged")
		require.Zero(t, buf.Len(), "only one line is expected")
		var entry map[string]any
		require.NoError(t, json.Unmarshal(line, &entry))
		return entry
	}

	t.Run("synthetic Ingress gateway is a warning that names the cost", func(t *testing.T) {
		buf := &bytes.Buffer{}
		builder, listener := build(t, true, buf, 3)
		builder.logSkippedListener(listener)

		entry := record(t, buf)
		require.Equal(t, "WARN", entry["level"])
		require.Contains(t, entry["msg"], "synthetic Ingress gateway")
		require.EqualValues(t, 3, entry["ingresses"], "the log must say how many Ingresses are dropped")
		require.Contains(t, entry["cause"], "--controller-port", "the log must say which flag holds the port")
		require.Equal(t, "default/ing:gateway", entry["objectKey"])
	})

	t.Run("ordinary Gateway stays informational", func(t *testing.T) {
		buf := &bytes.Buffer{}
		builder, listener := build(t, false, buf, 3)
		builder.logSkippedListener(listener)

		entry := record(t, buf)
		require.Equal(t, "INFO", entry["level"])
		require.Equal(t, "Skipping invalid listener", entry["msg"])
		require.NotContains(t, entry, "ingresses", "an ordinary Gateway publishes its cause in its status")
		require.NotContains(t, entry, "cause")
	})
}
