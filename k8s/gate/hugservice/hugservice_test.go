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
package hugservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func serviceHasPort(ports []corev1.ServicePort, portNumber int32) bool {
	for _, p := range ports {
		if p.Port == portNumber {
			return true
		}
	}
	return false
}

func port(name string, port, nodePort int32) corev1.ServicePort {
	return corev1.ServicePort{Name: name, Port: port, NodePort: nodePort, TargetPort: intstr.FromInt32(port)}
}

// vlPort builds a ServicePort as emitted by buildVirtualListenerServicePorts
// (TCP, TargetPort==Port). nodePort=0 means "unset".
func vlPort(name string, p, nodePort int32) corev1.ServicePort {
	return corev1.ServicePort{
		Name:       name,
		Protocol:   corev1.ProtocolTCP,
		Port:       p,
		NodePort:   nodePort,
		TargetPort: intstr.FromInt32(p),
	}
}

func TestPortsEqual(t *testing.T) {
	tests := []struct {
		name string
		a, b []corev1.ServicePort
		want bool
	}{
		{
			name: "both nil",
			want: true,
		},
		{
			name: "both empty",
			a:    []corev1.ServicePort{},
			b:    []corev1.ServicePort{},
			want: true,
		},
		{
			name: "identical single port",
			a:    []corev1.ServicePort{port("http", 80, 31080)},
			b:    []corev1.ServicePort{port("http", 80, 31080)},
			want: true,
		},
		{
			name: "identical multiple ports same order",
			a:    []corev1.ServicePort{port("http", 80, 31080), port("https", 443, 31443)},
			b:    []corev1.ServicePort{port("http", 80, 31080), port("https", 443, 31443)},
			want: true,
		},
		{
			name: "identical multiple ports different order",
			a:    []corev1.ServicePort{port("http", 80, 31080), port("https", 443, 31443)},
			b:    []corev1.ServicePort{port("https", 443, 31443), port("http", 80, 31080)},
			want: true,
		},
		{
			name: "different lengths",
			a:    []corev1.ServicePort{port("http", 80, 31080)},
			b:    []corev1.ServicePort{port("http", 80, 31080), port("https", 443, 31443)},
			want: false,
		},
		{
			name: "same name and port, different nodePort",
			a:    []corev1.ServicePort{port("http", 80, 31080)},
			b:    []corev1.ServicePort{port("http", 80, 31081)},
			want: true, // nodePort is Kubernetes-assigned, not compared
		},
		{
			name: "same name and nodePort, different port",
			a:    []corev1.ServicePort{port("http", 80, 31080)},
			b:    []corev1.ServicePort{port("http", 81, 31080)},
			want: false,
		},
		{
			name: "same port numbers, different name",
			a:    []corev1.ServicePort{port("http", 80, 31080)},
			b:    []corev1.ServicePort{port("http2", 80, 31080)},
			want: false,
		},
		{
			name: "one empty one not",
			a:    []corev1.ServicePort{},
			b:    []corev1.ServicePort{port("http", 80, 31080)},
			want: false,
		},
		{
			name: "same name, port, nodePort, different targetPort",
			a:    []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 31080, TargetPort: intstr.FromInt32(80)}},
			b:    []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 31080, TargetPort: intstr.FromInt32(8080)}},
			want: false,
		},
		{
			name: "same name, port, nodePort, targetPort int vs string same value",
			a:    []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 31080, TargetPort: intstr.FromInt32(80)}},
			b:    []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 31080, TargetPort: intstr.FromString("80")}},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := portsEqual(tc.a, tc.b)
			if got != tc.want {
				t.Errorf("portsEqual() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestBuildDesiredPortsPreservesNodePort covers the two NodePort-preservation:
// - a VL port matching an existing VL port by name/number.
// - a VL port matching a pre-seeded entry only by port number.
// Additionally, a brand-new listener must come out with NodePort=0 so
// Kubernetes allocates.
func TestBuildDesiredPortsPreservesNodePort(t *testing.T) {
	existing := []corev1.ServicePort{
		port("stat", 31024, 31721),         // reserved, kept verbatim
		vlPort("tls-31443", 31443, 31364),  // matches desired by name
		port("kube-example", 32132, 32132), // matches desired by port number
	}
	desiredVL := []corev1.ServicePort{
		vlPort("tls-31443", 31443, 0),
		vlPort("tls-32132", 32132, 0),
		vlPort("tls-40000", 40000, 0), // new listener, no existing match
	}
	want := []corev1.ServicePort{
		port("stat", 31024, 31721),
		vlPort("tls-31443", 31443, 31364),
		vlPort("tls-32132", 32132, 32132),
		vlPort("tls-40000", 40000, 0),
	}

	got := buildDesiredPorts(existing, desiredVL)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildDesiredPorts() mismatch\n  got  = %#v\n  want = %#v", got, want)
	}
}

// TestBuildDesiredPortsIsStable checks, after the first reconcile with
// Kubernetes filling any unset NodePorts, that a second reconcile is a
// no-op. This is what prevents the NodePort flip on each event batch.
func TestBuildDesiredPortsIsStable(t *testing.T) {
	desiredVL := []corev1.ServicePort{vlPort("tls-31443", 31443, 0)}
	first := buildDesiredPorts([]corev1.ServicePort{port("stat", 31024, 31024)}, desiredVL)
	for i := range first {
		if first[i].NodePort == 0 {
			first[i].NodePort = 30000 // simulate Kubernetes allocation
		}
	}
	if second := buildDesiredPorts(first, desiredVL); !reflect.DeepEqual(first, second) {
		t.Fatalf("reconcile is not stable\n  first  = %#v\n  second = %#v", first, second)
	}
}

// A VirtualListener port that carries a reserved number must be dropped from the
// Service port list: the number would appear twice, the apiserver rejects the
// whole patch, and every other listener would stop being published with it.
// Neighbouring ports must survive untouched.
func TestBuildDesiredPortsDropsReservedPortNumber(t *testing.T) {
	existing := []corev1.ServicePort{
		port("stat", 31024, 31721),
		port("metrics", 31060, 31060), // the number a listener must not take
	}
	desiredVL := []corev1.ServicePort{
		vlPort("http-31060", 31060, 0), // collides with the metrics port
		vlPort("tls-31443", 31443, 0),
	}
	want := []corev1.ServicePort{
		port("stat", 31024, 31721),
		port("metrics", 31060, 31060),
		vlPort("tls-31443", 31443, 0), // still published
	}

	got := buildDesiredPorts(existing, desiredVL)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildDesiredPorts() mismatch\n  got  = %#v\n  want = %#v", got, want)
	}

	// And the port list must not grow a duplicate: the reason the patch would be
	// refused in the first place.
	seen := map[int32]bool{}
	for _, p := range got {
		if seen[p.Port] {
			t.Fatalf("duplicate port %d in the desired Service ports: %#v", p.Port, got)
		}
		seen[p.Port] = true
	}
}

func newHugServiceTestClient(t *testing.T, svc *corev1.Service, failPatches *int) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if *failPatches > 0 {
				*failPatches = *failPatches - 1
				return errors.New("injected patch failure")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
}

func hugService(labels map[string]string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{
		Namespace: "controllers", Name: "hug-gw", Labels: labels,
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, Ports: ports},
	}
}

// A failed Service patch must be reported to the caller (as the ports that did
// not get published), not only logged: the listener on that port cannot be
// reported Programmed until the port exists. A later reconcile retries and
// succeeds once the patch goes through.
func TestReconcilePortsReportsAPatchFailureAndRetries(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"}, port("stat", 31024, 0))
	failures := 1
	c := newHugServiceTestClient(t, svc, &failures)
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)
	require.True(t, retryNeeded, "a failed patch must arm a retry")
	require.Contains(t, publication, tree.VirtualListenerName("tcp_9300"), "the VirtualListener whose port the failed patch left off the Service must be reported")
	require.ErrorContains(t, publication["tcp_9300"].Error(), "injected patch failure")
	require.Contains(t, publication["tcp_9300"].Error().Error(), "controllers/hug-gw", "the failure names the Service it could not patch")
	require.Equal(t, int32(9300), publication["tcp_9300"].PortNumber())
	require.False(t, publication["tcp_9300"].Transient(), "a rejected patch is a confirmed missing port")

	// The failed patch left the Service without the listener port.
	got := &corev1.Service{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: "controllers", Name: "hug-gw"}, got))
	require.False(t, serviceHasPort(got.Spec.Ports, 9300))

	publication, retryNeeded, _ = r.ReconcilePorts(ctx, vls)
	require.False(t, retryNeeded, "a successful retry needs no further retry")
	require.Empty(t, publication, "the retry publishes the port and clears the failure")

	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: "controllers", Name: "hug-gw"}, got))
	require.True(t, serviceHasPort(got.Spec.Ports, 9300), "the retry must add the listener port to the Service")
}

// A port already present on the Service stays published even when a later
// patch for another port fails: only the ports the failed patch left missing
// are reported.
func TestReconcilePortsOnlyReportsPortsMissingAfterAFailedPatch(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		port("stat", 31024, 0),
		vlPort("tcp-9300", 9300, 0),
	)
	failures := 1
	c := newHugServiceTestClient(t, svc, &failures)
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
		"tcp_9400": {Name: "tcp_9400", Port: 9400},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)
	require.True(t, retryNeeded)
	require.Contains(t, publication, tree.VirtualListenerName("tcp_9400"), "the VirtualListener whose port is missing after the failed patch must be reported")
	require.NotContains(t, publication, "tcp_9300", "the VirtualListener whose port is already on the Service is still published")
}

// A transient Service list failure cannot confirm any port: every desired
// port is reported unconfirmed so an already Programmed listener is not downgraded.
func TestReconcilePortsReportsAListFailureAsTransient(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("injected list failure")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
		"tcp_9400": {Name: "tcp_9400", Port: 9400},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)
	require.True(t, retryNeeded, "a failed list must arm a retry")

	require.Len(t, publication, 2)
	for name, port := range map[tree.VirtualListenerName]int32{"tcp_9300": 9300, "tcp_9400": 9400} {
		require.Contains(t, publication, name)
		require.Equal(t, port, publication[name].PortNumber())
		require.True(t, publication[name].Transient(), "a list failure cannot confirm the port")
		require.ErrorContains(t, publication[name].Error(), "injected list failure")
	}
}

// A patch failure that only had to remove a stale Service port leaves every
// listener port published, but it still failed: the caller must retry the
// Service reconcile instead of treating the empty publication as success.
func TestReconcilePortsReportsRetryNeededForStalePortRemovalFailure(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		port("stat", 31024, 0),
		vlPort("tcp-9300", 9300, 0),
		port("stale", 9999, 0),
	)
	failures := 1
	c := newHugServiceTestClient(t, svc, &failures)
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)
	require.Empty(t, publication, "no listener port is missing")
	require.True(t, retryNeeded, "the failed stale-port removal must still arm a retry")

	publication, retryNeeded, _ = r.ReconcilePorts(ctx, vls)
	require.Empty(t, publication)
	require.False(t, retryNeeded)

	got := &corev1.Service{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: "controllers", Name: "hug-gw"}, got))
	require.False(t, serviceHasPort(got.Spec.Ports, 9999), "the retry removes the stale port")
}

// A port missing from several matching Services reports one error joining
// their Service identities, and asks for a retry.
func TestReconcilePortsJoinsErrorsAcrossMatchingServices(t *testing.T) {
	ctx := context.Background()
	svcA := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	svcA.Name = "hug-a"
	svcB := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	svcB.Name = "hug-b"
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svcA, svcB).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return errors.New("injected patch failure")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)

	require.True(t, retryNeeded)
	require.Contains(t, publication, tree.VirtualListenerName("tcp_9300"))
	msg := publication["tcp_9300"].Error().Error()
	require.Contains(t, msg, "controllers/hug-a")
	require.Contains(t, msg, "controllers/hug-b")
}

// A permanent API error (BadRequest/Invalid) is marked Permanent and does not
// arm a retry, unlike a transient patch failure.
func TestReconcilePortsClassifiesPermanentPatchFailure(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return apierrors.NewBadRequest("bad port request")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)

	require.Contains(t, publication, tree.VirtualListenerName("tcp_9300"))
	require.True(t, publication["tcp_9300"].Permanent(), "a BadRequest cannot be fixed by retrying")
	require.False(t, retryNeeded, "a permanent failure must not arm a retry")
}

// A retrying reconcile logs the same failure at Error level only once; the
// repeat is downgraded to Debug so the backoff does not flood the log.
func TestReconcilePortsLogsRepeatedPatchFailureOnce(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	failures := 2
	c := newHugServiceTestClient(t, svc, &failures)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	r := New(c, "app.kubernetes.io/name", "hug", logger)
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
	}

	_, retryNeeded, _ := r.ReconcilePorts(ctx, vls)
	require.True(t, retryNeeded)
	_, retryNeeded, _ = r.ReconcilePorts(ctx, vls)
	require.True(t, retryNeeded)

	require.Equal(t, 1, strings.Count(buf.String(), "Failed to patch HUG service ports"))
}

// Authorization failures stay retryable: tokens rotate and RBAC bindings can be
// repaired without another watched event.
func TestReconcilePortsKeepsAuthorizationFailuresRetryable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "forbidden", err: apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "hug-gw", errors.New("denied"))},
		{name: "unauthorized", err: apierrors.NewUnauthorized("token expired")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					return tc.err
				},
			}).Build()
			r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
			vls := map[string]*tree.VirtualListener{
				"tcp_9300": {Name: "tcp_9300", Port: 9300},
			}

			publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)

			require.Contains(t, publication, tree.VirtualListenerName("tcp_9300"))
			require.False(t, publication["tcp_9300"].Permanent())
			require.True(t, publication["tcp_9300"].Retryable())
			require.True(t, retryNeeded)
		})
	}
}

// A permanent list failure is classified permanent (no retry) and verified is
// false because no Service was read.
func TestReconcilePortsClassifiesPermanentListFailure(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return apierrors.NewBadRequest("bad list request")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
	}

	publication, retryNeeded, verified := r.ReconcilePorts(ctx, vls)

	require.False(t, verified)
	require.False(t, retryNeeded)
	require.Contains(t, publication, tree.VirtualListenerName("tcp_9300"))
	require.Equal(t, tree.UnpublishedPermanentFailure, publication["tcp_9300"].Kind())
	require.True(t, publication["tcp_9300"].Permanent())
	require.False(t, publication["tcp_9300"].Transient())
}

// After a successful reconcile clears the failure, a later failure of the same
// class logs at Error again instead of staying at Debug.
func TestReconcilePortsLogsFailureAgainAfterSuccess(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		port("stat", 31024, 0), port("metrics", 31060, 0))
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	calls := 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			calls++
			if calls == 1 || calls == 3 {
				return errors.New("injected patch failure")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	r := New(c, "app.kubernetes.io/name", "hug", logger)
	vls9300 := map[string]*tree.VirtualListener{"tcp_9300": {Name: "tcp_9300", Port: 9300}}
	vlsBoth := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
		"tcp_9400": {Name: "tcp_9400", Port: 9400},
	}

	_, retry, _ := r.ReconcilePorts(ctx, vls9300)
	require.True(t, retry)
	_, retry, _ = r.ReconcilePorts(ctx, vls9300)
	require.False(t, retry)
	_, retry, _ = r.ReconcilePorts(ctx, vlsBoth)
	require.True(t, retry)

	require.Equal(t, 2, strings.Count(buf.String(), "Failed to patch HUG service ports"),
		"the failure after a success is logged at Error again")
}

// A VirtualListener without a name is skipped: its identity could not match a
// listener's VirtualListenerName.
func TestReconcilePortsSkipsUnnamedVirtualListener(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		port("stat", 31024, 0), port("metrics", 31060, 0))
	failures := 0
	c := newHugServiceTestClient(t, svc, &failures)
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"unnamed": {Port: 9300},
	}

	publication, retryNeeded, verified := r.ReconcilePorts(ctx, vls)

	require.True(t, verified)
	require.Empty(t, publication)
	require.False(t, retryNeeded)
}

// Merging a permanent failure with a retryable one keeps the port retryable
// and joins both Service errors.
func TestReconcilePortsMergesMixedServiceFailures(t *testing.T) {
	ctx := context.Background()
	svcA := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	svcA.Name = "hug-a"
	svcB := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	svcB.Name = "hug-b"
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svcA, svcB).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			if obj.GetName() == "hug-a" {
				return apierrors.NewBadRequest("bad port request")
			}
			return errors.New("transient patch failure")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{"tcp_9300": {Name: "tcp_9300", Port: 9300}}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)

	require.False(t, retryNeeded, "a permanent failure on one Service cannot be fixed by retrying")
	port := publication["tcp_9300"]
	require.Equal(t, tree.UnpublishedPermanentFailure, port.Kind())
	require.False(t, port.Retryable())
	require.Contains(t, port.Error().Error(), "controllers/hug-a")
	require.Contains(t, port.Error().Error(), "controllers/hug-b")
}

// A Service port that already exposes the listener port under another name is
// reachable: a rejected rename patch must not report the listener unpublished.
func TestReconcilePortsIgnoresServicePortNameForReachability(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		corev1.ServicePort{Name: "http", Protocol: corev1.ProtocolTCP, Port: 9300, TargetPort: intstr.FromInt32(9300)},
	)
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return errors.New("rename rejected")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{"tcp_9300": {Name: "tcp_9300", Port: 9300}}

	publication, retryNeeded, verified := r.ReconcilePorts(ctx, vls)

	require.True(t, verified)
	require.True(t, retryNeeded, "the rejected rename patch is retryable")
	require.Empty(t, publication, "the listener port is already reachable by port/protocol/target")
}

// A reserved Service port occupying the listener's port number and target
// mismatch is reported as a permanent unpublished port by ReconcilePorts.
func TestReconcilePortsReportsReservedPortCollision(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		corev1.ServicePort{Name: "stat", Protocol: corev1.ProtocolTCP, Port: 9300, TargetPort: intstr.FromInt32(31024)},
		port("metrics", 31060, 0),
	)
	failures := 0
	c := newHugServiceTestClient(t, svc, &failures)
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{"tcp_9300": {Name: "tcp_9300", Port: 9300}}

	publication, retryNeeded, verified := r.ReconcilePorts(ctx, vls)

	require.True(t, verified)
	require.False(t, retryNeeded)
	require.Contains(t, publication, tree.VirtualListenerName("tcp_9300"))
	port := publication[tree.VirtualListenerName("tcp_9300")]
	require.Equal(t, tree.UnpublishedPermanentFailure, port.Kind())
	require.Contains(t, port.Error().Error(), "reserved")
}

// A failed patch for another port merges with the reserved collision, and the
// permanent collision still dominates the retry decision.
func TestReconcilePortsMergesReservedCollisionWithPatchFailure(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		corev1.ServicePort{Name: "stat", Protocol: corev1.ProtocolTCP, Port: 9300, TargetPort: intstr.FromInt32(31024)},
		port("metrics", 31060, 0),
	)
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return errors.New("injected patch failure")
		},
	}).Build()
	r := New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	vls := map[string]*tree.VirtualListener{
		"tcp_9300": {Name: "tcp_9300", Port: 9300},
		"tcp_9400": {Name: "tcp_9400", Port: 9400},
	}

	publication, retryNeeded, _ := r.ReconcilePorts(ctx, vls)

	require.True(t, retryNeeded, "port 9400 can still be retried")
	require.Equal(t, tree.UnpublishedPermanentFailure, publication[tree.VirtualListenerName("tcp_9300")].Kind())
	require.Equal(t, tree.UnpublishedConfirmedMissing, publication[tree.VirtualListenerName("tcp_9400")].Kind())
}

// Log deduplication is by Kubernetes StatusReason: different messages with the
// same reason dedupe, while a different reason logs at Error again.
func TestReconcilePortsDedupesFailuresByStatusReason(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"})
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	calls := 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			calls++
			if calls <= 2 {
				return apierrors.NewConflict(schema.GroupResource{Resource: "services"}, svc.Name, fmt.Errorf("conflict %d", calls))
			}
			return apierrors.NewTooManyRequests("rate limited", 1)
		},
	}).Build()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	r := New(c, "app.kubernetes.io/name", "hug", logger)
	vls := map[string]*tree.VirtualListener{"tcp_9300": {Name: "tcp_9300", Port: 9300}}

	for range 3 {
		_, retry, _ := r.ReconcilePorts(ctx, vls)
		require.True(t, retry)
	}

	require.Equal(t, 2, strings.Count(buf.String(), "Failed to patch HUG service ports"),
		"two conflicts dedupe; a different reason logs at Error again")
}

// List failure logging dedupes until a successful list clears the source, and
// the failure after recovery logs at Error again.
func TestReconcilePortsListFailureDedupAndRecovery(t *testing.T) {
	ctx := context.Background()
	svc := hugService(map[string]string{"app.kubernetes.io/name": "hug"},
		port("stat", 31024, 0), port("metrics", 31060, 0))
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	failList := true
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if failList {
				return apierrors.NewInternalError(errors.New("list failed"))
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	r := New(c, "app.kubernetes.io/name", "hug", logger)

	_, _, _ = r.ReconcilePorts(ctx, map[string]*tree.VirtualListener{})
	_, _, _ = r.ReconcilePorts(ctx, map[string]*tree.VirtualListener{})
	require.Equal(t, 1, strings.Count(buf.String(), "Failed to list HUG services"))

	failList = false
	_, _, verified := r.ReconcilePorts(ctx, map[string]*tree.VirtualListener{})
	require.True(t, verified)
	failList = true
	_, _, _ = r.ReconcilePorts(ctx, map[string]*tree.VirtualListener{})
	require.Equal(t, 2, strings.Count(buf.String(), "Failed to list HUG services"),
		"a successful list clears the failure source")
}

func TestPruneLoggedServicesRemovesDeletedSources(t *testing.T) {
	r := New(nil, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler))
	r.lastLogged = map[string]string{
		"patch:controllers/gone": "Forbidden",
		"patch:controllers/kept": "Forbidden",
		"list":                   "InternalError",
	}

	r.pruneLoggedServices([]corev1.Service{{Namespace: "controllers", Name: "kept"}})

	require.NotContains(t, r.lastLogged, "patch:controllers/gone")
	require.Contains(t, r.lastLogged, "patch:controllers/kept")
	require.Contains(t, r.lastLogged, "list")
}

// Boundary returns: disabled label, zero matching Services, and a list failure
// with no desired listeners all return empty/unverified without retrying.
func TestReconcilePortsBoundaryReturns(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	empty := fake.NewClientBuilder().WithScheme(scheme).Build()
	vls := map[string]*tree.VirtualListener{"tcp_9300": {Name: "tcp_9300", Port: 9300}}

	pub, retry, verified := New(empty, "", "", slog.New(slog.DiscardHandler)).ReconcilePorts(ctx, vls)
	require.Nil(t, pub)
	require.False(t, retry)
	require.False(t, verified, "an empty label disables reconciliation")

	pub, retry, verified = New(empty, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler)).ReconcilePorts(ctx, vls)
	require.Nil(t, pub)
	require.False(t, retry)
	require.False(t, verified, "zero matching Services is not a verified reconcile")

	failList := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("list failed")
		},
	}).Build()
	pub, retry, verified = New(failList, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler)).
		ReconcilePorts(ctx, map[string]*tree.VirtualListener{})
	require.Nil(t, pub)
	require.False(t, retry, "a list failure with no desired listeners does not retry")
	require.False(t, verified)
}
