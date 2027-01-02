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
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/templates"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/index"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	corev1 "k8s.io/api/core/v1"
	discoveryV1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newTestServersMgr(namespace, name string, ports []corev1.ServicePort) *HaproxyConfMgrImpl {
	svc := &corev1.Service{}
	svc.Namespace, svc.Name = namespace, name
	svc.Spec.Ports = ports

	return &HaproxyConfMgrImpl{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		params: HaproxyConfMgrParams{
			HaproxyConfParams: HaproxyConfParams{
				Templates: templates.Templates{ServerNameTemplate: "SRV_{{ .POD_IP_PORT_HASH}}"},
			},
		},
		controllerStore: &tree.ControllerStore{
			ClusterStore: &store.ClusterStore{
				Services: map[client.ObjectKey]*corev1.Service{
					{Namespace: namespace, Name: name}: svc,
				},
			},
		},
	}
}

func TestGetServersForBackendNamedTargetPort(t *testing.T) {
	svcKey := client.ObjectKey{Namespace: "monitoring", Name: "vm-stack-grafana"}

	tests := []struct {
		name             string
		svcPorts         []corev1.ServicePort
		epsPorts         []discoveryV1.EndpointPort
		bePort           int32
		expectedAddrPort string
	}{
		{
			// Regression: a named targetPort different from the Service port name
			// (github issues #31 and #32). The EndpointSlice port name is the
			// Service port name, so matching on the targetPort name found nothing.
			name: "named targetPort differing from the Service port name",
			svcPorts: []corev1.ServicePort{
				{Name: "service", Port: 80, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("grafana")},
			},
			epsPorts: []discoveryV1.EndpointPort{
				{Name: new("service"), Protocol: new(corev1.ProtocolTCP), Port: new(int32(3000))},
			},
			bePort:           80,
			expectedAddrPort: "10.42.27.226:3000",
		},
		{
			name: "named targetPort equal to the Service port name",
			svcPorts: []corev1.ServicePort{
				{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("http")},
			},
			epsPorts: []discoveryV1.EndpointPort{
				{Name: new("http"), Protocol: new(corev1.ProtocolTCP), Port: new(int32(8080))},
			},
			bePort:           80,
			expectedAddrPort: "10.42.27.226:8080",
		},
		{
			name: "numeric targetPort",
			svcPorts: []corev1.ServicePort{
				{Name: "http", Port: 8080, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(8080)},
			},
			epsPorts: []discoveryV1.EndpointPort{
				{Name: new("http"), Protocol: new(corev1.ProtocolTCP), Port: new(int32(8080))},
			},
			bePort:           8080,
			expectedAddrPort: "10.42.27.226:8080",
		},
		{
			name: "unnamed single Service port",
			svcPorts: []corev1.ServicePort{
				{Port: 80, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(3000)},
			},
			epsPorts: []discoveryV1.EndpointPort{
				{Protocol: new(corev1.ProtocolTCP), Port: new(int32(3000))},
			},
			bePort:           80,
			expectedAddrPort: "10.42.27.226:3000",
		},
		{
			name: "multi-port Service selects the referenced port",
			svcPorts: []corev1.ServicePort{
				{Name: "metrics", Port: 8080, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("metrics")},
				{Name: "service", Port: 80, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("grafana")},
			},
			epsPorts: []discoveryV1.EndpointPort{
				{Name: new("metrics"), Protocol: new(corev1.ProtocolTCP), Port: new(int32(8080))},
				{Name: new("service"), Protocol: new(corev1.ProtocolTCP), Port: new(int32(3000))},
			},
			bePort:           80,
			expectedAddrPort: "10.42.27.226:3000",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := newTestServersMgr(svcKey.Namespace, svcKey.Name, tt.svcPorts)

			svcEndpoints := SvcEndpoints{
				{
					addressType: discoveryV1.AddressTypeIPv4,
					ports:       tt.epsPorts,
					endpoints: []discoveryV1.Endpoint{
						{Addresses: []string{"10.42.27.226"}},
					},
				},
			}

			servers, err := mgr.getServersForBackend(svcKey, BackendPort{backendName: "be", svcPort: tt.bePort}, svcEndpoints)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(servers) != 1 {
				t.Fatalf("expected 1 server, got %d (%v)", len(servers), servers)
			}
			for _, server := range servers {
				got := fmt.Sprintf("%s:%d", server.Address, *server.Port)
				if got != tt.expectedAddrPort {
					t.Errorf("expected server %s, got %s", tt.expectedAddrPort, got)
				}
			}
		})
	}
}

// A named targetPort can resolve to different numbers on different Pods: the
// EndpointSlices of the Service then carry one port number each, and every
// address must keep the number of its own slice.
func TestServersUseThePortOfTheirEndpointSlice(t *testing.T) {
	svcKey := client.ObjectKey{Namespace: "default", Name: "echo"}
	endpointSlice := func(name string, addressType discoveryV1.AddressType, port int32, ready bool, addresses ...string) *discoveryV1.EndpointSlice {
		eps := &discoveryV1.EndpointSlice{
			AddressType: addressType,
			Ports:       []discoveryV1.EndpointPort{{Name: new("http"), Protocol: new(corev1.ProtocolTCP), Port: new(port)}},
		}
		eps.Namespace, eps.Name = svcKey.Namespace, name
		eps.Labels = map[string]string{discoveryV1.LabelServiceName: svcKey.Name}
		for _, address := range addresses {
			eps.Endpoints = append(eps.Endpoints, discoveryV1.Endpoint{
				Addresses:  []string{address},
				Conditions: discoveryV1.EndpointConditions{Ready: new(ready)},
			})
		}
		return eps
	}
	otherPort := endpointSlice("echo-c", discoveryV1.AddressTypeIPv4, 7070, true, "10.0.0.3")
	otherPort.Ports[0].Name = new("metrics")

	tests := []struct {
		name        string
		slices      []client.Object
		disableIPv6 bool
		want        []string
	}{
		{name: "no slice gives no server"},
		{
			name: "one port number in two slices",
			slices: []client.Object{
				endpointSlice("echo-a", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.1"),
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.2"),
			},
			want: []string{"10.0.0.1:8080", "10.0.0.2:8080"},
		},
		{
			name: "two port numbers in two slices",
			slices: []client.Object{
				endpointSlice("echo-a", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.1"),
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv4, 9090, true, "10.0.0.2"),
			},
			want: []string{"10.0.0.1:8080", "10.0.0.2:9090"},
		},
		{
			name: "a slice without ready endpoints does not lend its port",
			slices: []client.Object{
				endpointSlice("echo-a", discoveryV1.AddressTypeIPv4, 8080, false, "10.0.0.1"),
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv4, 9090, true, "10.0.0.2"),
			},
			want: []string{"10.0.0.2:9090"},
		},
		{
			name: "a slice without the Service port gives no server",
			slices: []client.Object{
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv4, 9090, true, "10.0.0.2"),
				otherPort,
			},
			want: []string{"10.0.0.2:9090"},
		},
		{
			name: "an address listed in two slices gives one server",
			slices: []client.Object{
				endpointSlice("echo-a", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.1"),
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.1"),
			},
			want: []string{"10.0.0.1:8080"},
		},
		{
			name: "both address families",
			slices: []client.Object{
				endpointSlice("echo-a", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.1"),
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv6, 9090, true, "fd00::1"),
			},
			want: []string{"10.0.0.1:8080", "fd00::1:9090"},
		},
		{
			name: "a disabled address family is skipped",
			slices: []client.Object{
				endpointSlice("echo-a", discoveryV1.AddressTypeIPv4, 8080, true, "10.0.0.1"),
				endpointSlice("echo-b", discoveryV1.AddressTypeIPv6, 9090, true, "fd00::1"),
			},
			disableIPv6: true,
			want:        []string{"10.0.0.1:8080"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := newTestServersMgr(svcKey.Namespace, svcKey.Name, []corev1.ServicePort{
				{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("web")},
			})
			mgr.params.HaproxyConfParams.DisableIPv6 = tt.disableIPv6
			mgr.k8sClient = fake.NewClientBuilder().
				WithObjects(tt.slices...).
				WithIndex(&discoveryV1.EndpointSlice{}, index.EndpointSliceServiceNameIndexField, index.ServiceNameIndexFunc(mgr.logger)).
				Build()

			svcEndpoints, err := mgr.getSvcEndpoints(t.Context(), svcKey)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			servers, err := mgr.getServersForBackend(svcKey, BackendPort{backendName: "be", svcPort: 80}, svcEndpoints)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var got []string
			for _, server := range servers {
				got = append(got, fmt.Sprintf("%s:%d", server.Address, *server.Port))
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("expected servers %v, got %v", tt.want, got)
			}
		})
	}
}

func TestEndpointSliceUpdatesSkipDeletionWithoutOldObject(t *testing.T) {
	mgr := newTestServersMgr("default", "svc", nil)
	mgr.controllerStore.ClusterStore.Updates = store.NewClusterUpdates()
	updates := mgr.controllerStore.ClusterStore.Updates.EndpointSlices

	updates[types.NamespacedName{Namespace: "default", Name: "gone"}] = store.Update[*discoveryV1.EndpointSlice]{Status: store.StatusDeleted}

	live := &discoveryV1.EndpointSlice{
		Namespace: "default",
		Name:      "live",
		Labels:    map[string]string{"kubernetes.io/service-name": "svc"},
	}
	updates[types.NamespacedName{Namespace: "default", Name: "live"}] = store.Update[*discoveryV1.EndpointSlice]{Status: store.StatusUpserted, NewObject: live}

	result := mgr.endpointSliceUpdatedByService()

	if len(result) != 1 {
		t.Fatalf("expected only the live service, got %v", result)
	}
	if _, ok := result[client.ObjectKey{Namespace: "default", Name: "svc"}]; !ok {
		t.Fatalf("expected live endpoint slice to map to its service, got %v", result)
	}
}
