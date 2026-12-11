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

package status

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// A status write that fails leaves the published value in place. The Gateway is
// otherwise unchanged, so the preparation pass would skip it forever; the
// failed write must keep it in the pass until it succeeds.
func TestPrepareGatewayUpdatesRetriesAFailedStatusWrite(t *testing.T) {
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{Namespace: gwKey.Namespace, Name: gwKey.Name},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, gatewayv1.Install(scheme))
	updater := &StatusUpdaterImpl{config: StatusUpdaterConf{
		logger:     slog.Default(),
		client:     fake.NewClientBuilder().WithScheme(scheme).Build(),
		extractGVK: testExtractGVK,
	}}
	gateways := map[types.NamespacedName]*tree.Gateway{gwKey: gw}

	require.Empty(t, updater.prepareGatewayUpdates(context.Background(), gateways),
		"an unchanged Gateway whose status is already published is skipped")

	updater.noteStatusWrite(gw.K8sResource, gwKey, errors.New("conflict"))
	require.Len(t, updater.prepareGatewayUpdates(context.Background(), gateways), 1,
		"a failed status write is prepared again even though the Gateway is unchanged")

	updater.noteStatusWrite(gw.K8sResource, gwKey, nil)
	require.Empty(t, updater.prepareGatewayUpdates(context.Background(), gateways),
		"a successful write clears the retry")
}
