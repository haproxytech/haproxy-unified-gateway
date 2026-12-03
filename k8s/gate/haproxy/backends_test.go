// Copyright 2025 HAProxy Technologies LLC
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
	"io"
	"log/slog"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
)

// newTestOwnerTrackingMgr builds a manager with only what the backend release
// path touches: the owner set and the cycle's impacted backends.
func newTestOwnerTrackingMgr() *HaproxyConfMgrImpl {
	return &HaproxyConfMgrImpl{
		logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		backendOwners: NewBackendOwners(),
		backendsImpactedInCycle: BackendsImpactedInCycle{
			Upserted:     map[string]map[client.ObjectKey]BackendImpactedInCycle{},
			Deleted:      map[string]struct{}{},
			Unreferenced: map[string]struct{}{},
		},
	}
}

// TestDropHTTPRouteBackendsKeepsSharedBackend covers a route deleted or
// invalidated while another route still owns its backend: two routes targeting
// the same Service port produce one backend name. Ownership is released and
// the backend is refreshed, never deleted.
func TestDropHTTPRouteBackendsKeepsSharedBackend(t *testing.T) {
	const ns = "app"
	const beName = "hug_app_svc_80__"
	remaining := client.ObjectKey{Namespace: ns, Name: "route-a"}
	dropped := client.ObjectKey{Namespace: ns, Name: "route-b"}

	drops := map[string]func(*HaproxyConfMgrImpl, client.ObjectKey) error{
		"deleted": func(m *HaproxyConfMgrImpl, k client.ObjectKey) error {
			return m.onDeletedHTTPRoute(k, nil)
		},
		"invalid": func(m *HaproxyConfMgrImpl, k client.ObjectKey) error {
			return m.onInvalidHTTPRouteUpserted(k, nil)
		},
	}

	for name, drop := range drops {
		t.Run(name, func(t *testing.T) {
			mgr := newTestOwnerTrackingMgr()
			for _, key := range []client.ObjectKey{remaining, dropped} {
				if err := mgr.backendOwners.addHTTPRoute(beName, key, &gatewayv1.HTTPRoute{}); err != nil {
					t.Fatalf("addHTTPRoute(%v): %v", key, err)
				}
			}

			if err := drop(mgr, dropped); err != nil {
				t.Fatalf("drop: %v", err)
			}

			if _, deleted := mgr.backendsImpactedInCycle.Deleted[beName]; deleted {
				t.Fatal("a backend another route still owns must not be scheduled for deletion")
			}
			if _, refreshed := mgr.backendsImpactedInCycle.Unreferenced[beName]; !refreshed {
				t.Fatal("expected the backend to be refreshed for its remaining owner")
			}
		})
	}
}

// TestDropHTTPRouteBackendsDeletesLastOwner covers the other half: once the
// last owner releases the backend, it is scheduled for deletion.
func TestDropHTTPRouteBackendsDeletesLastOwner(t *testing.T) {
	const ns = "app"
	const beName = "hug_app_svc_80__"
	route := client.ObjectKey{Namespace: ns, Name: "route-a"}

	mgr := newTestOwnerTrackingMgr()
	if err := mgr.backendOwners.addHTTPRoute(beName, route, &gatewayv1.HTTPRoute{}); err != nil {
		t.Fatal(err)
	}

	if err := mgr.onDeletedHTTPRoute(route, nil); err != nil {
		t.Fatal(err)
	}

	if _, deleted := mgr.backendsImpactedInCycle.Deleted[beName]; !deleted {
		t.Fatal("expected the backend to be scheduled for deletion once its last owner is gone")
	}
}

// TestDropTLSRouteBackendsKeepsBackendOwnedByHTTPRoute covers sharing across
// route kinds: the last-owner test spans every owner type.
func TestDropTLSRouteBackendsKeepsBackendOwnedByHTTPRoute(t *testing.T) {
	const ns = "app"
	const beName = "hug_app_svc_80__"
	httpRoute := client.ObjectKey{Namespace: ns, Name: "route-a"}
	tlsRoute := client.ObjectKey{Namespace: ns, Name: "tls-route-a"}

	mgr := newTestOwnerTrackingMgr()
	if err := mgr.backendOwners.addHTTPRoute(beName, httpRoute, &gatewayv1.HTTPRoute{}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.backendOwners.addTLSRoute(beName, tlsRoute, &gatewayv1alpha2.TLSRoute{}); err != nil {
		t.Fatal(err)
	}

	if err := mgr.onDeletedTLSRoute(tlsRoute, nil); err != nil {
		t.Fatal(err)
	}

	if _, deleted := mgr.backendsImpactedInCycle.Deleted[beName]; deleted {
		t.Fatal("a backend an HTTPRoute still owns must not be deleted when its TLSRoute goes")
	}
	if _, refreshed := mgr.backendsImpactedInCycle.Unreferenced[beName]; !refreshed {
		t.Fatal("expected the backend to be refreshed for its remaining HTTPRoute owner")
	}
}
