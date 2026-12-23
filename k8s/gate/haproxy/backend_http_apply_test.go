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
	"reflect"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestApplyHTTPRouteSessionPersistence(t *testing.T) {
	cookieType := gatewayv1.CookieBasedSessionPersistence
	for _, tt := range []struct {
		name      string
		backend   string
		persist   *gatewayv1.SessionPersistence
		wantName  string
		wantMax   int64
		wantError bool
	}{
		{name: "nil persistence adds no cookie"},
		{
			name:    "a non-cookie type adds no cookie",
			persist: &gatewayv1.SessionPersistence{Type: new(gatewayv1.HeaderBasedSessionPersistence)},
		},
		{
			name:     "a cookie name is kept",
			backend:  "HUG_ns_svc_80",
			persist:  &gatewayv1.SessionPersistence{Type: &cookieType, Cookie: &gatewayv1.CookieConfig{Name: new(gatewayv1.CookieName("session"))}},
			wantName: "session",
		},
		{
			name:     "a missing cookie name derives from the backend name",
			backend:  "HUG_ns_svc_80",
			persist:  &gatewayv1.SessionPersistence{Type: &cookieType},
			wantName: "gwapi-hug_ns_svc_80",
		},
		{
			name:     "an absolute timeout sets the cookie maxlife in seconds",
			backend:  "be",
			persist:  &gatewayv1.SessionPersistence{Type: &cookieType, AbsoluteTimeout: new(gatewayv1.Duration("90s"))},
			wantName: "gwapi-be", wantMax: 90,
		},
		{
			name:     "an invalid absolute timeout is reported and still applies the cookie",
			backend:  "be",
			persist:  &gatewayv1.SessionPersistence{Type: &cookieType, AbsoluteTimeout: new(gatewayv1.Duration("later"))},
			wantName: "gwapi-be", wantError: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &models.Backend{Name: tt.backend}

			err := applyHTTPRouteSessionPersistence(backend, tt.persist)

			if tt.wantError {
				if err == nil {
					t.Fatal("expected an error for the invalid duration")
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantName == "" {
				if backend.Cookie != nil || backend.DynamicCookieKey != "" {
					t.Errorf("no cookie must be added, got %+v", backend.Cookie)
				}
				return
			}
			if backend.Cookie == nil || backend.Cookie.Name == nil || *backend.Cookie.Name != tt.wantName {
				t.Fatalf("cookie name: want %q, got %+v", tt.wantName, backend.Cookie)
			}
			if backend.Cookie.Type != "insert" || !backend.Cookie.Dynamic {
				t.Errorf("cookie must be inserted and dynamic, got %+v", backend.Cookie)
			}
			if backend.Cookie.Maxlife != tt.wantMax {
				t.Errorf("cookie maxlife: want %d, got %d", tt.wantMax, backend.Cookie.Maxlife)
			}
			if backend.DynamicCookieKey != cookieKey {
				t.Errorf("dynamic cookie key: want %q, got %q", cookieKey, backend.DynamicCookieKey)
			}
		})
	}
}

func TestApplyHTTPRouteTimeouts(t *testing.T) {
	defaultTimeout := int64(50000)
	for _, tt := range []struct {
		name     string
		timeouts *gatewayv1.HTTPRouteTimeouts
		want     int64
	}{
		{name: "nil timeouts keep the server timeout", want: defaultTimeout},
		{name: "no backend request timeout keeps the server timeout", timeouts: &gatewayv1.HTTPRouteTimeouts{}, want: defaultTimeout},
		{name: "a backend request timeout is written in milliseconds", timeouts: &gatewayv1.HTTPRouteTimeouts{BackendRequest: new(gatewayv1.Duration("10s"))}, want: 10000},
		{name: "sub-second values are kept", timeouts: &gatewayv1.HTTPRouteTimeouts{BackendRequest: new(gatewayv1.Duration("1500ms"))}, want: 1500},
		{name: "an invalid duration keeps the server timeout", timeouts: &gatewayv1.HTTPRouteTimeouts{BackendRequest: new(gatewayv1.Duration("soon"))}, want: defaultTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &models.Backend{ServerTimeout: &defaultTimeout}

			applyHTTPRouteTimeouts(backend, tt.timeouts)

			if backend.ServerTimeout == nil || *backend.ServerTimeout != tt.want {
				t.Errorf("server timeout: want %d, got %v", tt.want, backend.ServerTimeout)
			}
		})
	}
}

func TestApplyHTTPRouteRetry(t *testing.T) {
	crRetries := int64(5)
	for _, tt := range []struct {
		name      string
		retry     *gatewayv1.HTTPRouteRetry
		wantTries *int64
		wantOn    string
	}{
		{name: "nil retry keeps the backend", wantTries: &crRetries, wantOn: "conn-failure 503"},
		{name: "no codes retries connection failures", retry: &gatewayv1.HTTPRouteRetry{}, wantTries: new(int64(1)), wantOn: "conn-failure 0rtt-rejected"},
		{name: "zero attempts disables retries", retry: &gatewayv1.HTTPRouteRetry{Attempts: new(0)}, wantTries: new(int64(0)), wantOn: "conn-failure 0rtt-rejected"},
		{
			name:      "codes replace the inherited conditions",
			retry:     &gatewayv1.HTTPRouteRetry{Attempts: new(3), Codes: []gatewayv1.HTTPRouteRetryStatusCode{503, 504}},
			wantTries: new(int64(3)), wantOn: "conn-failure 0rtt-rejected 503 504",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &models.Backend{Retries: &crRetries, RetryOn: "conn-failure 503"}

			applyHTTPRouteRetry(backend, tt.retry)

			if backend.Retries == nil || *backend.Retries != *tt.wantTries {
				t.Errorf("retries: want %d, got %v", *tt.wantTries, backend.Retries)
			}
			if backend.RetryOn != tt.wantOn {
				t.Errorf("retry_on: want %q, got %q", tt.wantOn, backend.RetryOn)
			}
		})
	}
}

func TestGetBackendHash(t *testing.T) {
	attempts := func(n int) *gatewayv1.HTTPRouteRetry { return &gatewayv1.HTTPRouteRetry{Attempts: &n} }
	hash := func(retry *gatewayv1.HTTPRouteRetry) string { return getFilterHash(nil, nil, retry) }

	if got := hash(nil); got != "_" {
		t.Errorf("a rule without filters or retry must keep hash %q, got %q", "_", got)
	}
	same := hash(attempts(3))
	if another := hash(attempts(3)); another != same {
		t.Error("equal retry settings must share one hash")
	}
	for _, other := range []*gatewayv1.HTTPRouteRetry{
		nil,
		attempts(4),
		{Codes: []gatewayv1.HTTPRouteRetryStatusCode{503}},
	} {
		if same == hash(other) {
			t.Errorf("retry %+v must not share the hash of %+v", attempts(3), other)
		}
	}
}

// Filters stay part of the hash when a retry is set.
func TestGetBackendHashKeepsFilters(t *testing.T) {
	retry := &gatewayv1.HTTPRouteRetry{}
	if getFilterHash([]gatewayv1.HTTPRouteFilter{corsFilter()}, nil, retry) == getFilterHash(nil, nil, retry) {
		t.Error("different filters must give different hashes")
	}
}

// Two rules of one route that differ only by retry must own two backends.
func TestRetryGivesRulesSeparateBackends(t *testing.T) {
	routeKey := k8stypes.NamespacedName{Namespace: "ns", Name: "route"}
	mgr := newNoBackendRefsTestMgr()
	refs := []gatewayv1.HTTPBackendRef{{Name: "svc", Port: new(gatewayv1.PortNumber(80))}}
	plain := backendRefsRule(nil, blockedPrefixMatches(), refs, true)
	withRetry := backendRefsRule(nil, blockedPrefixMatches(), refs, true)
	withRetry.K8sResource.Retry = &gatewayv1.HTTPRouteRetry{Attempts: new(3)}

	if err := mgr.upsertHTTPRouteBackends(routeKey, noBackendRefsRoute(plain, withRetry)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mgr.backendsImpactedInCycle.Upserted) != 2 {
		t.Fatalf("expected one backend per retry setting, got %v", mgr.backendsImpactedInCycle.Upserted)
	}
}

// Adding, changing and removing retry moves a rule between backends. A rule
// without retry keeps the plain backend, also when another rule shares it.
func TestRetryLifecycleAcrossCycles(t *testing.T) {
	mgr := newNoBackendRefsTestMgr()
	shared := k8stypes.NamespacedName{Namespace: "ns", Name: "shared"}
	owner := k8stypes.NamespacedName{Namespace: "ns", Name: "owner"}
	svc := k8stypes.NamespacedName{Namespace: "ns", Name: "svc"}
	refs := []gatewayv1.HTTPBackendRef{{Name: "svc", Port: new(gatewayv1.PortNumber(80))}}
	plainRule := backendRefsRule(nil, blockedPrefixMatches(), refs, true)
	retryRule := func(attempts int) *tree.HTTPRouteRule {
		rule := backendRefsRule(nil, blockedPrefixMatches(), refs, true)
		rule.K8sResource.Retry = &gatewayv1.HTTPRouteRetry{Attempts: &attempts}
		return rule
	}
	name := func(retry *gatewayv1.HTTPRouteRetry) string {
		return mgr.mustBackendName(t, svc, 80, getFilterHash(nil, nil, retry))
	}
	plain, retryThree, retryFive := name(nil), name(&gatewayv1.HTTPRouteRetry{Attempts: new(3)}), name(&gatewayv1.HTTPRouteRetry{Attempts: new(5)})
	upsert := func(routeKey k8stypes.NamespacedName, rule *tree.HTTPRouteRule) {
		mgr.backendsImpactedInCycle = BackendsImpactedInCycle{
			Upserted:     map[string]map[client.ObjectKey]BackendImpactedInCycle{},
			Deleted:      map[string]struct{}{},
			Unreferenced: map[string]struct{}{},
		}
		if err := mgr.upsertHTTPRouteBackends(routeKey, noBackendRefsRoute(rule)); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	owns := func(routeKey k8stypes.NamespacedName, backend string) bool {
		_, ok := mgr.backendOwners.getBackendsReferencedByHTTPRoute(routeKey)[backend]
		return ok
	}
	cleanup := func() {
		if err := mgr.cleanupUnreferencedBackends(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	upsert(shared, plainRule)
	// A second owner of the plain backend: adding retry must not delete it.
	upsert(owner, plainRule)
	if !owns(owner, plain) {
		t.Fatalf("the plain rule must own %q", plain)
	}

	upsert(owner, retryRule(3))
	if !owns(owner, retryThree) || owns(owner, plain) {
		t.Fatalf("the retry rule must own only %q", retryThree)
	}
	cleanup()
	if _, ok := mgr.backendsImpactedInCycle.Deleted[plain]; ok {
		t.Error("a backend that another rule still owns must not be deleted")
	}
	if !owns(shared, plain) || !mgr.backendOwners.hasOwners(plain) {
		t.Error("the shared rule must keep the plain backend")
	}

	upsert(owner, retryRule(5))
	if !owns(owner, retryFive) || owns(owner, retryThree) {
		t.Fatalf("a changed retry must move the rule from %q to %q", retryThree, retryFive)
	}
	if _, ok := mgr.backendsImpactedInCycle.Unreferenced[retryThree]; !ok {
		t.Errorf("the previous backend %q must be released", retryThree)
	}
	cleanup()
	if _, ok := mgr.backendsImpactedInCycle.Deleted[retryThree]; !ok {
		t.Errorf("backend %q must be deleted once its last owner left", retryThree)
	}

	upsert(owner, plainRule)
	if !owns(owner, plain) || owns(owner, retryFive) {
		t.Fatalf("a removed retry must move the rule back to %q", plain)
	}
	cleanup()
	if _, ok := mgr.backendsImpactedInCycle.Deleted[retryFive]; !ok {
		t.Errorf("backend %q must be deleted once its last owner left", retryFive)
	}
	if _, ok := mgr.backendsImpactedInCycle.Deleted[plain]; ok {
		t.Error("a backend that another rule still owns must not be deleted")
	}
}

func (b *HaproxyConfMgrImpl) mustBackendName(t *testing.T, svc k8stypes.NamespacedName, port int32, hash string) string {
	t.Helper()
	name, err := b.getBackendName(svc, port, hash)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return name
}

// Routing maps and endpoint lookup must name the backend that carries the retry.
func TestRetryBackendFeedsMapsAndServers(t *testing.T) {
	routeMgr, route, files := noBackendRefsMapFixture()
	mgr := routeMgr.topManager
	refs := []gatewayv1.HTTPBackendRef{{Name: "svc", Port: new(gatewayv1.PortNumber(80))}}
	rule := routeMapRule(gatewayv1.HTTPRouteMatch{}, refs)
	rule.K8sResource.Retry = &gatewayv1.HTTPRouteRetry{Attempts: new(3)}
	route.Rules = []*tree.HTTPRouteRule{rule}

	applyHTTPRouteMaps(t, routeMgr, route, files)

	retryBackend := mgr.mustBackendName(t, k8stypes.NamespacedName{Namespace: "ns", Name: "svc"}, 80,
		getFilterHash(nil, nil, rule.K8sResource.Retry))
	entry := files[1].Entries[maps.EntryKey{Hostname: "l1/r1", Path: "/"}]
	if entry == nil || maps.BuildRouteValue(entry.DesiredValue) != retryBackend {
		t.Fatalf("the map must target %q, got %+v", retryBackend, entry)
	}

	services := map[k8stypes.NamespacedName]map[BackendPort]struct{}{}
	routeKey := k8stypes.NamespacedName{Namespace: "ns", Name: "route"}
	mgr.controllerStore.GateTree = &tree.GateTree{HTTPRoutes: map[k8stypes.NamespacedName]*tree.HTTPRoute{routeKey: route}}
	mgr.backendsByServiceForHTTPRoute(map[client.ObjectKey]int64{routeKey: 1}, retryBackend, services)
	want := map[BackendPort]struct{}{{backendName: retryBackend, svcPort: 80}: {}}
	if !reflect.DeepEqual(services[k8stypes.NamespacedName{Namespace: "ns", Name: "svc"}], want) {
		t.Errorf("the retry backend must receive the Service endpoints, got %v", services)
	}
}

func TestNewBackendRetryWinsOverBackendCR(t *testing.T) {
	cr := &v3.Backend{}
	cr.Spec.Retries = new(int64(5))
	cr.Spec.RetryOn = "conn-failure 503"
	mgr := newTestBackendMgr(map[k8stypes.NamespacedName]*v3.Backend{{Namespace: "ns", Name: "cr"}: cr}, nil)
	mgr.params.DefaultsSectionName = "haproxytech"

	for _, tt := range []struct {
		name      string
		retry     *gatewayv1.HTTPRouteRetry
		wantTries int64
		wantOn    string
	}{
		{name: "no retry keeps the CR", wantTries: 5, wantOn: "conn-failure 503"},
		{name: "retry replaces the CR", retry: &gatewayv1.HTTPRouteRetry{Attempts: new(2)}, wantTries: 2, wantOn: "conn-failure 0rtt-rejected"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			be, err := mgr.newBackend(backendParams{
				Name:          "be",
				BackendRef:    crBackendRef("cr"),
				HTTPRetry:     tt.retry,
				Namespace:     "ns",
				IsHTTPBackend: true,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if be.Retries == nil || *be.Retries != tt.wantTries {
				t.Errorf("retries: want %d, got %v", tt.wantTries, be.Retries)
			}
			if be.RetryOn != tt.wantOn {
				t.Errorf("retry_on: want %q, got %q", tt.wantOn, be.RetryOn)
			}
		})
	}
}
