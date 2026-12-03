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
package objtypes

import (
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	v1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"
)

var (
	ObjectTypeGatewayClass   = &gatewayv1.GatewayClass{}
	ObjectTypeGateway        = &gatewayv1.Gateway{}
	ObjectTypeHTTPRoute      = &gatewayv1.HTTPRoute{}
	ObjectTypeService        = &v1.Service{}
	ObjectTypeSecret         = &v1.Secret{}
	ObjectTypeHugGate        = &v3.HugGate{}
	ObjectTypeBackend        = &v3.Backend{}
	ObjectTypeFrontend       = &v3.Frontend{}
	ObjectTypeFrontendPolicy = &v3.FrontendPolicy{}
	ObjectTypeGlobal         = &v3.Global{}
	ObjectTypeDefaults       = &v3.Defaults{}
	ObjectTypeTLSRoute       = &gatewayv1alpha2.TLSRoute{}
	ObjectTypeTCPRoute       = &gatewayv1.TCPRoute{}
	ObjectTypeRefGrant       = &gatewayv1beta1.ReferenceGrant{}
	ObjectTypeIngress        = &networkingv1.Ingress{}
	ObjectTypeIngressClass   = &networkingv1.IngressClass{}
	ObjectTypeListenerSet    = &gatewayv1.ListenerSet{}

	// ObjectTypeIngressBackendCR is a generic (unstructured) handle on the
	// foreign kubernetes-ingress Backend CR. It is watched and stored
	// unstructured so HUG carries no build dependency on the kubernetes-ingress
	// project; the payload is converted to *v3.Backend on the fly at resolution
	// time. The GVK must match the CRD installed in the cluster.
	ObjectTypeIngressBackendCR = &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "ingress.v3.haproxy.org/v3",
		"kind":       "Backend",
	}}
)

var (
	KindHTTPRoute = "HTTPRoute"
	KindTLSRoute  = "TLSRoute"
	KindGRPCRoute = "GRPCRoute"
	KindTCPRoute  = "TCPRoute"
	KindUDPRoute  = "UDPRoute"
)

var (
	RouteKindHTTP = gatewayv1.RouteGroupKind{Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: gatewayv1.Kind(KindHTTPRoute)}
	RouteKindTLS  = gatewayv1.RouteGroupKind{Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: gatewayv1.Kind(KindTLSRoute)}
	RouteKindGRPC = gatewayv1.RouteGroupKind{Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: gatewayv1.Kind(KindGRPCRoute)}
	RouteKindTCP  = gatewayv1.RouteGroupKind{Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: gatewayv1.Kind(KindTCPRoute)}
	RouteKindUDP  = gatewayv1.RouteGroupKind{Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: gatewayv1.Kind(KindUDPRoute)}
)
