// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package metadata_test

import (
	"encoding/json"
	"testing"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/protocols"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The producer side of UID filtering: FrontendMetaData records the owner UID
// alongside its generation.
func TestFrontendMetaDataRecordsOwnerUID(t *testing.T) {
	gwKey := types.NamespacedName{}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Generation: 2, UID: "gw-uid",
		},
	}
	store := &tree.ControllerStore{
		GateTree: &tree.GateTree{Gateways: map[types.NamespacedName]*tree.Gateway{gwKey: gw}},
	}
	manager := metadata.NewManager(nil, store, "link")
	vListener := tree.NewVirtualListener(protocols.ProtocolCategoryInsecure, 80)
	vListener.Listeners = []*tree.Listener{{
		K8sGatewayListener: &gatewayv1.Listener{Name: "http", Port: 80, Protocol: gatewayv1.HTTPProtocolType},
		OwnerKind:          tree.OwnerKindGateway,
	}}

	md := manager.FrontendMetaData(vListener)
	raw, err := json.Marshal(md)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(raw, &parsed))
	hug, ok := parsed["hug"].(map[string]any)
	require.True(t, ok)
	gatewayOwners, ok := hug["Gateway"].(map[string]any)
	require.True(t, ok)
	owner, ok := gatewayOwners["/"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(2), owner["Generation"])
	require.Equal(t, "gw-uid", owner["UID"])
}

func TestFrontendMetaDataRecordsSelectedFrontendCRUID(t *testing.T) {
	manager := metadata.NewManager(nil, &tree.ControllerStore{GateTree: &tree.GateTree{}}, "link")
	vListener := tree.NewVirtualListener(protocols.ProtocolCategoryInsecure, 80)
	vListener.FrontendPolicyAttachment = &tree.FrontendPolicyAttachment{
		FrontendCR: &v3.Frontend{
			Namespace: "ns", Name: "selected", Generation: 3, UID: "fe-uid",
		},
	}

	md := manager.FrontendMetaData(vListener)
	raw, err := json.Marshal(md)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(raw, &parsed))
	hug, ok := parsed["hug"].(map[string]any)
	require.True(t, ok)
	frontendOwners, ok := hug["Frontend"].(map[string]any)
	require.True(t, ok)
	owner, ok := frontendOwners["ns/selected"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(3), owner["Generation"])
	require.Equal(t, "fe-uid", owner["UID"])
}
