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
package tree

import (
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/caps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
	objtypes "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/object-types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func exampleSupportedKinds() managedRouteGroupKindsByProtocol {
	return managedRouteGroupKindsByProtocol{
		gatewayv1.HTTPProtocolType:  {objtypes.RouteKindHTTP, objtypes.RouteKindGRPC},
		gatewayv1.HTTPSProtocolType: {objtypes.RouteKindHTTP, objtypes.RouteKindGRPC},
		gatewayv1.TLSProtocolType:   {objtypes.RouteKindTLS, objtypes.RouteKindTCP},
		gatewayv1.UDPProtocolType:   {objtypes.RouteKindUDP},
		gatewayv1.TCPProtocolType:   {objtypes.RouteKindTCP},
	}
}

func TestPartitionRouteKinds(t *testing.T) {
	tests := []struct {
		name             string
		listener         gatewayv1.Listener
		expectedKinds    []gatewayv1.RouteGroupKind
		expectedRejected []gatewayv1.RouteGroupKind
	}{
		{
			name: "HTTP protocol, no allowed kinds specified",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.HTTPProtocolType,
			},
			expectedKinds: []gatewayv1.RouteGroupKind{objtypes.RouteKindGRPC, objtypes.RouteKindHTTP},
		},
		{
			name: "TLS protocol, no allowed kinds specified",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.TLSProtocolType,
			},
			expectedKinds: []gatewayv1.RouteGroupKind{objtypes.RouteKindTCP, objtypes.RouteKindTLS},
		},
		{
			name: "HTTP protocol, empty allowed kinds",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.HTTPProtocolType,
				AllowedRoutes: &gatewayv1.AllowedRoutes{
					Kinds: []gatewayv1.RouteGroupKind{},
				},
			},
			expectedKinds: []gatewayv1.RouteGroupKind{objtypes.RouteKindGRPC, objtypes.RouteKindHTTP},
		},
		{
			name: "HTTP protocol, nil allowed kinds",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.HTTPProtocolType,
				AllowedRoutes: &gatewayv1.AllowedRoutes{
					Kinds: nil,
				},
			},
			expectedKinds: []gatewayv1.RouteGroupKind{objtypes.RouteKindGRPC, objtypes.RouteKindHTTP},
		},
		{
			name: "HTTP protocol, with allowed kinds (intersection)",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.HTTPProtocolType,
				AllowedRoutes: &gatewayv1.AllowedRoutes{
					Kinds: []gatewayv1.RouteGroupKind{
						objtypes.RouteKindHTTP, // supported
						objtypes.RouteKindTCP,  // not supported for HTTP
					},
				},
			},
			expectedKinds:    []gatewayv1.RouteGroupKind{objtypes.RouteKindHTTP},
			expectedRejected: []gatewayv1.RouteGroupKind{objtypes.RouteKindTCP},
		},
		{
			name: "HTTP protocol, with allowed kinds, none supported",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.HTTPProtocolType,
				AllowedRoutes: &gatewayv1.AllowedRoutes{
					Kinds: []gatewayv1.RouteGroupKind{
						objtypes.RouteKindTLS,
					},
				},
			},
			expectedKinds:    []gatewayv1.RouteGroupKind{},
			expectedRejected: []gatewayv1.RouteGroupKind{objtypes.RouteKindTLS},
		},
		{
			// Every rejected kind must be reported, not just one of them: the
			// message names them all so a user does not fix them one round-trip
			// at a time.
			name: "HTTP protocol, several unsupported kinds are all rejected",
			listener: gatewayv1.Listener{
				Protocol: gatewayv1.HTTPProtocolType,
				AllowedRoutes: &gatewayv1.AllowedRoutes{
					Kinds: []gatewayv1.RouteGroupKind{
						objtypes.RouteKindTLS,
						objtypes.RouteKindHTTP,
						objtypes.RouteKindUDP,
					},
				},
			},
			expectedKinds:    []gatewayv1.RouteGroupKind{objtypes.RouteKindHTTP},
			expectedRejected: []gatewayv1.RouteGroupKind{objtypes.RouteKindTLS, objtypes.RouteKindUDP},
		},
		{
			name: "Unsupported protocol",
			listener: gatewayv1.Listener{
				Protocol: "foo",
			},
			expectedKinds: []gatewayv1.RouteGroupKind{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kept, rejected := partitionRouteKinds(tt.listener.Protocol, tt.listener.AllowedRoutes, exampleSupportedKinds())
			assert.Equal(t, tt.expectedKinds, kept, "kept kinds")
			assert.Equal(t, tt.expectedRejected, rejected, "rejected kinds")
		})
	}
}

// Two listeners conflict on hostname exactly when their normalised hostnames are
// equal -- the property the detection now relies on, having replaced a pairwise
// predicate by a claim index keyed on that normalised form. Every case of the
// predicate's table is kept, because each states a rule of the Gateway API rather
// than a fact about the old implementation.
func Test_normalizedHostname(t *testing.T) {
	tests := []struct {
		name      string
		hostname1 string
		hostname2 string
		want      bool
	}{
		{
			name:      "exact match",
			hostname1: "example.com",
			hostname2: "example.com",
			want:      true,
		},
		{
			name:      "case-insensitive match",
			hostname1: "Example.com",
			hostname2: "example.com",
			want:      true,
		},
		{
			name:      "wildcards are identical",
			hostname1: "*.example.com",
			hostname2: "*.example.com",
			want:      true,
		},
		{
			name:      "both empty - two catch-all listeners conflict",
			hostname1: "",
			hostname2: "",
			want:      true,
		},
		// The following pairs are different hostname values: specificity rules (exact >
		// wildcard > empty) always produce an unambiguous winner, so no conflict.
		{
			name:      "wildcard vs matching specific - no conflict (specific beats wildcard)",
			hostname1: "*.example.com",
			hostname2: "foo.example.com",
			want:      false,
		},
		{
			name:      "specific vs matching wildcard - no conflict (specific beats wildcard)",
			hostname1: "foo.example.com",
			hostname2: "*.example.com",
			want:      false,
		},
		{
			name:      "wildcard vs parent domain - no conflict",
			hostname1: "*.example.com",
			hostname2: "example.com",
			want:      false,
		},
		{
			name:      "two different wildcards - no conflict",
			hostname1: "*.foo.com",
			hostname2: "*.bar.com",
			want:      false,
		},
		{
			name:      "two different exact hostnames - no conflict",
			hostname1: "one.com",
			hostname2: "two.com",
			want:      false,
		},
		{
			name:      "empty vs specific - no conflict (empty coexists with specific)",
			hostname1: "",
			hostname2: "one.com",
			want:      false,
		},
		{
			name:      "specific vs empty - no conflict (empty coexists with specific)",
			hostname1: "one.com",
			hostname2: "",
			want:      false,
		},
		{
			name:      "empty vs wildcard - no conflict (empty coexists with wildcard)",
			hostname1: "",
			hostname2: "*.example.com",
			want:      false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := gatewayv1.Hostname(tt.hostname1)
			second := gatewayv1.Hostname(tt.hostname2)
			conflict := normalizedHostname(&first) == normalizedHostname(&second)
			assert.Equal(t, tt.want, conflict)
		})
	}

	// An unset hostname is a catch-all, which is the same claim as an explicitly
	// empty one: the detection reaches this function with the spec's pointer, so the
	// nil path is the common one in production and has to agree with the other.
	t.Run("nil and empty are the same claim", func(t *testing.T) {
		empty := gatewayv1.Hostname("")
		assert.Equal(t, normalizedHostname(nil), normalizedHostname(&empty))
	})
}

// newListenerForPortTest builds a Listener + parent Gateway minimally wired
// for checkPort + BuildConditions. Other checks are left empty so the only
// failure mode under test is the port-permission check.
func newListenerForPortTest(port int32) (*Listener, *Gateway) {
	gw := &Gateway{
		K8sResource: &gatewayv1.Gateway{
			Name: "gw", Namespace: "default", Generation: 1,
		},
	}
	l := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name:     "http",
			Port:     gatewayv1.PortNumber(port),
			Protocol: gatewayv1.HTTPProtocolType,
		},
		Conditions: make(generic.Conditions),
	}
	return l, gw
}

func TestCheckPort_BuildConditions(t *testing.T) {
	const (
		acceptedT   = generic.ConditionType("Accepted")
		programmedT = generic.ConditionType("Programmed")
	)

	// The two management endpoints of the instance: a listener on one of them
	// passes every other check and still can never be served, because the socket
	// is held by this process or by the HAProxy this controller drives.
	management := mgmtports.UnavailabilityReasons{
		31060: "controller metrics endpoint (--controller-port)",
		1024:  "HAProxy stats frontend (--stats-port)",
	}

	tests := []struct {
		name                      string
		port                      int32
		binder                    caps.PortBinder
		portUnavailabilityReasons mgmtports.UnavailabilityReasons
		wantValid                 bool
		wantAccepted              bool
		wantAcceptedCond          metav1.ConditionStatus
		wantProgCond              metav1.ConditionStatus
		// wantMessage is a substring of the published message; empty means the
		// capability message, which is the only other rejection cause here.
		wantMessage string
	}{
		{
			name:             "privileged port without cap rejected",
			port:             80,
			binder:           caps.Static(1024, false),
			wantValid:        false,
			wantAccepted:     false,
			wantAcceptedCond: metav1.ConditionFalse,
			wantProgCond:     metav1.ConditionFalse,
		},
		{
			name:             "privileged port with cap accepted",
			port:             80,
			binder:           caps.Static(1024, true),
			wantValid:        true,
			wantAccepted:     true,
			wantAcceptedCond: metav1.ConditionTrue,
			wantProgCond:     metav1.ConditionUnknown, // Pending
		},
		{
			name:             "unprivileged port without cap accepted",
			port:             8080,
			binder:           caps.Static(1024, false),
			wantValid:        true,
			wantAccepted:     true,
			wantAcceptedCond: metav1.ConditionTrue,
			wantProgCond:     metav1.ConditionUnknown, // Pending
		},
		{
			name:             "sysctl-relaxed allows port 80 without cap",
			port:             80,
			binder:           caps.Static(0, false),
			wantValid:        true,
			wantAccepted:     true,
			wantAcceptedCond: metav1.ConditionTrue,
			wantProgCond:     metav1.ConditionUnknown,
		},
		{
			name:             "nil binder is a no-op",
			port:             80,
			binder:           nil,
			wantValid:        true,
			wantAccepted:     true,
			wantAcceptedCond: metav1.ConditionTrue,
			wantProgCond:     metav1.ConditionUnknown,
		},
		{
			name:                      "metrics port rejected",
			port:                      31060,
			binder:                    caps.Static(1024, false),
			portUnavailabilityReasons: management,
			wantValid:                 false,
			wantAccepted:              false,
			wantAcceptedCond:          metav1.ConditionFalse,
			wantProgCond:              metav1.ConditionFalse,
			wantMessage:               "--controller-port",
		},
		{
			// The capability is irrelevant: even a process allowed to bind
			// everything cannot share a socket it already holds.
			name:                      "reserved port rejected with CAP_NET_BIND_SERVICE",
			port:                      1024,
			binder:                    caps.Static(1024, true),
			portUnavailabilityReasons: management,
			wantValid:                 false,
			wantAccepted:              false,
			wantAcceptedCond:          metav1.ConditionFalse,
			wantProgCond:              metav1.ConditionFalse,
			wantMessage:               "--stats-port",
		},
		{
			// A non-reserved port next to a reserved set is untouched: the
			// reservation must not leak onto the rest of the listeners.
			name:                      "non-reserved port still accepted",
			port:                      8443,
			binder:                    caps.Static(1024, false),
			portUnavailabilityReasons: management,
			wantValid:                 true,
			wantAccepted:              true,
			wantAcceptedCond:          metav1.ConditionTrue,
			wantProgCond:              metav1.ConditionUnknown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l, gw := newListenerForPortTest(tc.port)
			l.checkPort(tc.binder, tc.portUnavailabilityReasons)
			l.BuildConditions(gw, listenerPreviousStatus{})

			assert.Equal(t, tc.wantValid, l.Valid, "Valid")
			assert.Equal(t, tc.wantAccepted, l.Accepted, "Accepted field")

			acc, ok := l.Conditions.GetCondition(acceptedT)
			if assert.True(t, ok, "Accepted condition missing") {
				assert.Equal(t, tc.wantAcceptedCond, acc.Status, "Accepted status")
			}
			prog, ok := l.Conditions.GetCondition(programmedT)
			if assert.True(t, ok, "Programmed condition missing") {
				assert.Equal(t, tc.wantProgCond, prog.Status, "Programmed status")
			}
			if !tc.wantAccepted {
				wantMessage := tc.wantMessage
				if wantMessage == "" {
					wantMessage = "CAP_NET_BIND_SERVICE"
				}
				assert.Contains(t, acc.Message, wantMessage,
					"rejection message should explain the cause")
			}
		})
	}
}

// When an earlier check has already rejected the listener, checkPort must
// not run — otherwise its Reason=Invalid would overwrite the more specific
// reason (e.g. UnsupportedProtocol) during the merge in BuildConditions.
func TestCheckPort_SkipsWhenEarlierCheckFailed(t *testing.T) {
	l, _ := newListenerForPortTest(80)
	l.CheckProtocol = CheckResult{
		Valid:      false,
		Conditions: l.conditionsFor(conditions.VerdictUnsupportedProtocol, "unsupported"),
	}

	l.checkPort(caps.Static(1024, false), nil)

	assert.Empty(t, l.CheckPort.Conditions, "checkPort should be a no-op when an earlier check already rejected the listener")
}

// The accessors are the only place that knows where a listener's attributes come
// from. They must read the ListenerSet entry when the listener was contributed by
// one, the Gateway listener otherwise, and never panic on a Listener with no
// source attached — the field they replaced was a value, so reading it from a
// zero-value Listener could not crash.
func TestListenerAccessors(t *testing.T) {
	hostname := gatewayv1.Hostname("gw.example.com")
	entryHostname := gatewayv1.Hostname("ls.example.com")
	terminate := gatewayv1.TLSModeTerminate

	t.Run("reads the Gateway listener", func(t *testing.T) {
		l := &Listener{K8sGatewayListener: &gatewayv1.Listener{
			Name:          "gw-http",
			Port:          80,
			Protocol:      gatewayv1.HTTPProtocolType,
			Hostname:      &hostname,
			AllowedRoutes: &gatewayv1.AllowedRoutes{},
		}}

		assert.False(t, l.FromListenerSet())
		assert.Equal(t, gatewayv1.SectionName("gw-http"), l.Name())
		assert.Equal(t, gatewayv1.PortNumber(80), l.Port())
		assert.Equal(t, gatewayv1.HTTPProtocolType, l.Protocol())
		assert.Equal(t, &hostname, l.Hostname())
		assert.Nil(t, l.TLS())
		assert.NotNil(t, l.AllowedRoutes())
	})

	t.Run("reads the ListenerSet entry", func(t *testing.T) {
		l := &Listener{K8sListenerSetListenerEntry: &gatewayv1.ListenerEntry{
			Name:     "ls-https",
			Port:     443,
			Protocol: gatewayv1.HTTPSProtocolType,
			Hostname: &entryHostname,
			TLS:      &gatewayv1.ListenerTLSConfig{Mode: &terminate},
		}}

		assert.True(t, l.FromListenerSet())
		assert.Equal(t, gatewayv1.SectionName("ls-https"), l.Name())
		assert.Equal(t, gatewayv1.PortNumber(443), l.Port())
		assert.Equal(t, gatewayv1.HTTPSProtocolType, l.Protocol())
		assert.Equal(t, &entryHostname, l.Hostname())
		assert.NotNil(t, l.TLS())
		assert.Nil(t, l.AllowedRoutes())
	})

	t.Run("no source attached returns zero values without panicking", func(t *testing.T) {
		l := &Listener{}

		assert.False(t, l.FromListenerSet())
		assert.Empty(t, l.Name())
		assert.Zero(t, l.Port())
		assert.Empty(t, l.Protocol())
		assert.Nil(t, l.Hostname())
		assert.Nil(t, l.TLS())
		assert.Nil(t, l.AllowedRoutes())
	})

	t.Run("the ListenerSet entry wins when both are set", func(t *testing.T) {
		// Not a state the builders may produce, but the accessors must still be
		// total rather than depend on an unenforced invariant.
		l := &Listener{
			K8sGatewayListener:          &gatewayv1.Listener{Name: "from-gateway", Port: 80},
			K8sListenerSetListenerEntry: &gatewayv1.ListenerEntry{Name: "from-listenerset", Port: 443},
		}

		assert.Equal(t, gatewayv1.SectionName("from-listenerset"), l.Name())
		assert.Equal(t, gatewayv1.PortNumber(443), l.Port())
	})
}

// An object reference in a listener is relative to the resource that declares it.
// GEP-1713: "ReferenceGrants applied to a Gateway are not inherited by child
// ListenerSets", and the converse. So the "from" side of the grant question, and
// the namespace an unqualified reference resolves in, both follow the owner --
// never the Gateway the listener happens to be served on.
func TestListenerReferencesFollowTheOwner(t *testing.T) {
	gw := client.ObjectKey{Namespace: "infra", Name: "shared"}
	ls := client.ObjectKey{Namespace: "tenant-a", Name: "app"}

	gatewayListener := &Listener{
		ListenerKey: gatewayListenerKey(gw, "https"),
		OwnerKind:   kindGateway,
	}
	listenerSetListener := &Listener{
		ListenerKey: listenerSetListenerKey(gw, ls, "https"),
		OwnerKind:   kindListenerSet,
	}

	t.Run("grant from", func(t *testing.T) {
		assert.Equal(t,
			GrantFrom{Group: gatewayv1.GroupName, Kind: "Gateway", Namespace: "infra"},
			gatewayListener.referenceGrantFrom(),
		)

		// The whole point: a grant written "from: Gateway in infra" must NOT answer
		// for this listener, and one written "from: ListenerSet in tenant-a" must.
		assert.Equal(t,
			GrantFrom{Group: gatewayv1.GroupName, Kind: "ListenerSet", Namespace: "tenant-a"},
			listenerSetListener.referenceGrantFrom(),
		)
	})

	t.Run("owner description", func(t *testing.T) {
		// Reproduces the wording the condition message has always had for a Gateway
		// listener, so an existing message is unchanged: "... for listener in
		// gateway infra/shared".
		assert.Equal(t, "gateway infra/shared", gatewayListener.ownerDescription())
		assert.Equal(t, "listenerset tenant-a/app", listenerSetListener.ownerDescription())
	})

	t.Run("unqualified certificateRef resolves in the owner namespace", func(t *testing.T) {
		certRef := gatewayv1.SecretObjectReference{Name: "tls"}

		assert.Equal(t,
			types.NamespacedName{Namespace: "infra", Name: "tls"},
			gatewayListener.certificateRefKey(certRef),
		)
		assert.Equal(t,
			types.NamespacedName{Namespace: "tenant-a", Name: "tls"},
			listenerSetListener.certificateRefKey(certRef),
			"resolving in the Gateway's namespace would read a Secret the ListenerSet never named",
		)
	})

	t.Run("a qualified certificateRef keeps its own namespace", func(t *testing.T) {
		elsewhere := gatewayv1.Namespace("certs")
		certRef := gatewayv1.SecretObjectReference{Name: "tls", Namespace: &elsewhere}

		assert.Equal(t,
			types.NamespacedName{Namespace: "certs", Name: "tls"},
			listenerSetListener.certificateRefKey(certRef),
		)
	})
}

// A verdict the vocabulary cannot spell must not come back as an empty condition
// set. That value already means something else here -- a check with nothing to
// report -- and taking it that way has a consequence well past a missing line in a
// status: with no Conflicted condition, BuildConditions leaves Accepted true and
// Valid set, so UpdateListenerProgrammedCondition stops skipping the listener and
// marks it Programmed, while the virtual-listener builder never put it in a
// frontend. A listener reported as programmed that serves nothing.
//
// The reachable case is the one below: checkConflict is the only check whose
// verdict is read from data rather than written as a constant.
func TestUnspellableVerdictRejectsTheListenerInstead(t *testing.T) {
	l, _ := newListenerForPortTest(80)

	rendered := l.conditionsFor(conditions.ListenerConditionVerdict("NotAVerdict"), "ignored")

	accepted, exists := rendered.GetCondition(generic.ConditionType(gatewayv1.ListenerConditionAccepted))
	assert.True(t, exists, "the fallback must still say something, or the listener reads as accepted")
	assert.Equal(t, metav1.ConditionFalse, accepted.Status)
	assert.Equal(t, string(gatewayv1.ListenerReasonInvalid), accepted.Reason)
	assert.Contains(t, accepted.Message, "NotAVerdict",
		"the gap belongs in the message, where someone reading the resource can see it")
	assert.Contains(t, accepted.Message, l.Key().String(),
		"and it has to name which listener could not be reported")
}

// The whole chain, from the one check that reads its verdict from the conflict
// table: a table entry claiming a conflict with a verdict nobody can spell must
// The kinds set closes that chain by construction: checkConflict can no longer
// hand conditionsFor a verdict outside the two constants, because it derives the
// verdict from the kinds rather than reading one out of the table. What is left is
// the next mistake -- adding a conflict kind and forgetting to extend the
// derivation -- and that is what this pins: an unknown kind makes the entry
// conflicting with no verdict to name it, and the listener must still come out
// rejected rather than accepted-and-programmed.
func TestUnknownConflictKindLeavesListenerRejected(t *testing.T) {
	l, _ := newListenerForPortTest(80)
	other := gatewayListenerKey(client.ObjectKey{Namespace: "ns", Name: "gw"}, "other")
	const kindNobodyDerives conflictKinds = 1 << 7

	require.Empty(t, l.conflictVerdict(kindNobodyDerives), "the premise: this kind has no verdict")

	l.checkConflict(map[gatewayv1.PortNumber]conflictsByListener{
		80: {
			l.Key(): kindNobodyDerives,
			other:   conflictOnProtocol,
		},
	})

	assert.NotEmpty(t, l.CheckConflict.Conditions,
		"an entry with no verdict is what silently made the listener acceptable")

	l.BuildConditions(&Gateway{K8sResource: &gatewayv1.Gateway{}}, listenerPreviousStatus{})

	assert.False(t, l.Valid, "a listener nothing serves must not be reported as programmable")
	assert.False(t, l.Accepted)
}

// The same two kinds of conflict, reported differently depending on what declared
// the listener -- which is why the derivation lives on the Listener and not on the
// set of kinds. The Gateway API gives a ListenerSet entry the reason
// ListenerConflict for a listener in several conflicts, and gives a Gateway's own
// listeners no word for it.
func TestConflictVerdictFollowsTheVocabulary(t *testing.T) {
	gwKey := client.ObjectKey{Namespace: "ns", Name: "gw"}
	gatewayListener := &Listener{
		ListenerKey:        gatewayListenerKey(gwKey, "https"),
		K8sGatewayListener: &gatewayv1.Listener{Name: "https"},
	}
	entry := &Listener{
		ListenerKey:                 listenerSetListenerKey(gwKey, client.ObjectKey{Namespace: "ns", Name: "ls"}, "https"),
		K8sListenerSetListenerEntry: &gatewayv1.ListenerEntry{Name: "https"},
	}
	both := conflictOnProtocol | conflictOnHostname

	t.Run("a single kind reads the same on both", func(t *testing.T) {
		for _, l := range []*Listener{gatewayListener, entry} {
			assert.Equal(t, conditions.VerdictProtocolConflict, l.conflictVerdict(conflictOnProtocol))
			assert.Equal(t, conditions.VerdictHostnameConflict, l.conflictVerdict(conflictOnHostname))
			assert.Empty(t, l.conflictVerdict(noConflict))
		}
	})

	t.Run("an entry in both conflicts says so", func(t *testing.T) {
		assert.Equal(t, conditions.VerdictSeveralConflicts, entry.conflictVerdict(both))
	})

	t.Run("a Gateway listener in both reports the coarser one", func(t *testing.T) {
		assert.Equal(t, conditions.VerdictProtocolConflict, gatewayListener.conflictVerdict(both),
			"its vocabulary has no reason for several conflicts, so it must not derive one")
	})

	// The consequence of getting that wrong, stated where it can be checked: a
	// verdict the vocabulary cannot spell would take the Unreportable fallback, and a
	// listener conflicting on two counts would be published as unreportable.
	t.Run("the Gateway vocabulary can spell every verdict derived for it", func(t *testing.T) {
		for _, conflicts := range []conflictKinds{conflictOnProtocol, conflictOnHostname, both} {
			rendered, err := conditions.NewGatewayListenerConditions(
				gatewayListener.conflictVerdict(conflicts), "message from the check",
			)
			assert.NoError(t, err)
			assert.NotEmpty(t, rendered)
		}
	})
}

// The message is the only place a Gateway listener can learn it is in two
// conflicts, its reason having no word for it. Naming them only when there is more
// than one keeps every existing message unchanged.
func TestCompositeConflictNamesItsKindsInTheMessage(t *testing.T) {
	acceptedType := generic.ConditionType(gatewayv1.ListenerConditionAccepted)
	conflictedType := generic.ConditionType(gatewayv1.ListenerConditionConflicted)

	messageFor := func(conflicts conflictKinds) string {
		l, _ := newListenerForPortTest(80)
		other := gatewayListenerKey(client.ObjectKey{Namespace: "ns", Name: "gw"}, "other")
		l.checkConflict(map[gatewayv1.PortNumber]conflictsByListener{
			80: {l.Key(): conflicts, other: conflictOnProtocol},
		})
		cond, ok := l.CheckConflict.Conditions.GetCondition(conflictedType)
		require.True(t, ok, "a conflicting listener must report the Conflicted condition")
		require.NotEmpty(t, l.CheckConflict.Conditions[acceptedType],
			"and the companion refusal, or it reads as accepted")
		return cond.Message
	}

	assert.Equal(t, "Conflicting listeners: other", messageFor(conflictOnProtocol),
		"one kind: the message is unchanged")
	assert.Equal(t, "Conflicting listeners: other", messageFor(conflictOnHostname))
	assert.Equal(t, "Conflicting listeners: other (conflicts on protocol and hostname)",
		messageFor(conflictOnProtocol|conflictOnHostname),
		"two kinds: the reason names one, so the message has to name both")
}

// checkCertificateRefs must refuse an ungranted cross-namespace reference with
// RefNotPermitted even when the Secret does not exist, and keep
// InvalidCertificateRef for the missing-secret case the grant does allow --
// same namespace, or granted from elsewhere (v1.7 conformance:
// GatewaySecretMissingReferenceGrant).
func TestCheckCertificateRefs_VerdictOrder(t *testing.T) {
	crossNs := gatewayv1.Namespace("certs")
	newListener := func(certRef gatewayv1.SecretObjectReference) *Listener {
		terminate := gatewayv1.TLSModeTerminate
		return &Listener{
			ListenerKey:              gatewayListenerKey(client.ObjectKey{Namespace: "infra", Name: "gw"}, "https"),
			OwnerKind:                kindGateway,
			ExemptFromReferenceGrant: false,
			K8sGatewayListener: &gatewayv1.Listener{
				Name:     "https",
				Port:     443,
				Protocol: gatewayv1.HTTPSProtocolType,
				TLS: &gatewayv1.ListenerTLSConfig{
					Mode:            &terminate,
					CertificateRefs: []gatewayv1.SecretObjectReference{certRef},
				},
			},
		}
	}
	resolvedRefs := func(t *testing.T, l *Listener) string {
		t.Helper()
		cond, ok := l.CheckSecret.Conditions.GetCondition(generic.ConditionType(gatewayv1.ListenerConditionResolvedRefs))
		require.True(t, ok, "a rejected certificateRef must report ResolvedRefs")
		return cond.Reason
	}

	t.Run("cross-namespace and ungranted, secret missing", func(t *testing.T) {
		l := newListener(gatewayv1.SecretObjectReference{Name: "missing", Namespace: &crossNs})
		l.checkCertificateRefs(nil, NewReferenceGrantManager())
		assert.False(t, l.CheckSecret.Valid)
		assert.Equal(t, string(gatewayv1.ListenerReasonRefNotPermitted), resolvedRefs(t, l))
	})

	t.Run("same namespace, secret missing", func(t *testing.T) {
		l := newListener(gatewayv1.SecretObjectReference{Name: "missing"})
		l.checkCertificateRefs(nil, NewReferenceGrantManager())
		assert.False(t, l.CheckSecret.Valid)
		assert.Equal(t, string(gatewayv1.ListenerReasonInvalidCertificateRef), resolvedRefs(t, l))
	})
}

// The previous Programmed condition of a listener is read from the resource that
// declares it. An entry looked up in its parent Gateway's status.listeners finds a
// homonym -- the API allows an entry to share a name with a Gateway listener -- and
// adopts a condition about a different object. The same lookup now goes to the
// ListenerSet, whose status carries the entry and whose generation is the one its
// conditions observe.
func TestBuildConditionsReadsTheDeclaringResourceStatus(t *testing.T) {
	gwKey := client.ObjectKey{Namespace: "infra", Name: "gw"}
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	const (
		gatewayGeneration     = int64(7)
		listenerSetGeneration = int64(3)
	)
	created := metav1.NewTime(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))

	published := func(conditionType string, status metav1.ConditionStatus, generation int64) metav1.Condition {
		return metav1.Condition{
			Type:               conditionType,
			Status:             status,
			Reason:             "Programmed",
			Message:            "programmed",
			ObservedGeneration: generation,
			LastTransitionTime: metav1.NewTime(created.Add(time.Hour)),
		}
	}

	// gatewayPublishedProgrammed is a Gateway that has already published a fresh
	// Programmed condition for a listener named http -- the homonym an entry must not
	// inherit.
	gatewayPublishedProgrammed := func() *Gateway {
		return &Gateway{K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name,
			Generation: gatewayGeneration, CreationTimestamp: created,
			Status: gatewayv1.GatewayStatus{Listeners: []gatewayv1.ListenerStatus{{
				Name:       "http",
				Conditions: []metav1.Condition{published(string(gatewayv1.ListenerConditionProgrammed), metav1.ConditionTrue, gatewayGeneration)},
			}}},
		}}
	}

	listenerSet := func(programmed *metav1.Condition) *ListenerSet {
		treeLs := &ListenerSet{K8sResource: &gatewayv1.ListenerSet{
			Namespace: lsKey.Namespace, Name: lsKey.Name,
			Generation: listenerSetGeneration, CreationTimestamp: created,
		}}
		if programmed != nil {
			treeLs.K8sResource.Status.Listeners = []gatewayv1.ListenerEntryStatus{{
				Name:       "http",
				Conditions: []metav1.Condition{*programmed},
			}}
		}
		return treeLs
	}

	ownListener := func() *Listener {
		return &Listener{
			ListenerKey:        gatewayListenerKey(gwKey, "http"),
			K8sGatewayListener: &gatewayv1.Listener{Name: "http", Port: 80, Protocol: gatewayv1.HTTPProtocolType},
			OwnerKind:          kindGateway,
			Conditions:         make(generic.Conditions),
		}
	}

	entry := func() *Listener {
		return &Listener{
			ListenerKey:                 listenerSetListenerKey(gwKey, lsKey, "http"),
			K8sListenerSetListenerEntry: &gatewayv1.ListenerEntry{Name: "http", Port: 8080, Protocol: gatewayv1.HTTPProtocolType},
			OwnerKind:                   kindListenerSet,
			Conditions:                  make(generic.Conditions),
		}
	}

	newStore := func(gw *Gateway, treeLs *ListenerSet) *ControllerStore {
		s := &ControllerStore{GateTree: &GateTree{
			Gateways:     map[types.NamespacedName]*Gateway{gwKey: gw},
			ListenerSets: map[types.NamespacedName]*ListenerSet{},
		}}
		if treeLs != nil {
			s.GateTree.ListenerSets[lsKey] = treeLs
		}
		return s
	}

	programmedStatus := func(t *testing.T, l *Listener) metav1.ConditionStatus {
		t.Helper()
		cond, ok := l.programmedCondition()
		require.True(t, ok, "the Programmed condition must be present")
		return cond.Status
	}

	t.Run("a Gateway listener keeps its own published condition", func(t *testing.T) {
		gw := gatewayPublishedProgrammed()
		l := ownListener()

		l.BuildConditions(gw, newStore(gw, nil).previousStatusOf(l))

		assert.Equal(t, metav1.ConditionTrue, programmedStatus(t, l))
	})

	t.Run("an entry does not adopt a homonym Gateway condition", func(t *testing.T) {
		gw := gatewayPublishedProgrammed()
		l := entry()

		l.BuildConditions(gw, newStore(gw, listenerSet(nil)).previousStatusOf(l))

		assert.Equal(t, metav1.ConditionUnknown, programmedStatus(t, l),
			"the Gateway's http listener is a different object; its condition must not describe this entry")
	})

	t.Run("an entry reads its own ListenerSet condition and resets a non-True one", func(t *testing.T) {
		gw := gatewayPublishedProgrammed()
		// False, while the Gateway's homonym publishes True. If the Gateway's
		// condition were read, the listener would stay True; reading the entry's
		// own condition discards its stale False and re-derives Pending.
		cond := published(string(gatewayv1.ListenerEntryConditionProgrammed), metav1.ConditionFalse, listenerSetGeneration)
		cond.Message = "programmed by the ListenerSet"
		l := entry()

		l.BuildConditions(gw, newStore(gw, listenerSet(&cond)).previousStatusOf(l))

		preserved, ok := l.programmedCondition()
		require.True(t, ok)
		assert.Equal(t, metav1.ConditionUnknown, preserved.Status,
			"a False condition describes the invalid listener; it must not be carried into the valid one")
		assert.Equal(t, string(gatewayv1.ListenerEntryReasonPending), preserved.Reason)
	})

	t.Run("a condition from another generation is discarded", func(t *testing.T) {
		gw := gatewayPublishedProgrammed()
		cond := published(string(gatewayv1.ListenerEntryConditionProgrammed), metav1.ConditionTrue, listenerSetGeneration-1)
		l := entry()

		l.BuildConditions(gw, newStore(gw, listenerSet(&cond)).previousStatusOf(l))

		assert.Equal(t, metav1.ConditionUnknown, programmedStatus(t, l),
			"the resource moved, so the published condition may no longer hold")
	})

	t.Run("an Unknown condition is not preserved", func(t *testing.T) {
		gw := gatewayPublishedProgrammed()
		cond := published(string(gatewayv1.ListenerEntryConditionProgrammed), metav1.ConditionUnknown, listenerSetGeneration)
		l := entry()

		l.BuildConditions(gw, newStore(gw, listenerSet(&cond)).previousStatusOf(l))

		assert.Equal(t, metav1.ConditionUnknown, programmedStatus(t, l))
	})

	t.Run("the resolved identity is the declaring resource's", func(t *testing.T) {
		gw := gatewayPublishedProgrammed()
		store := newStore(gw, listenerSet(nil))

		assert.Equal(t, gatewayGeneration, store.previousStatusOf(ownListener()).generation)
		assert.Equal(t, listenerSetGeneration, store.previousStatusOf(entry()).generation,
			"an entry observes its ListenerSet, not the Gateway it attaches to")
		assert.Equal(t, created, store.previousStatusOf(entry()).creationTimestamp)
	})
}

// A listener that was invalid when its certificateRefs Secret was missing carries
// Programmed=False/Invalid at the current generation. Once the listener is valid,
// that condition must not be preserved (issue #42): the caller re-derives Pending,
// which also forces the frontend to reprogram and carry the owner into the apply
// result.
func TestFreshProgrammedPreservesOnlyTrue(t *testing.T) {
	created := metav1.NewTime(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	const generation = int64(3)

	previous := func(status metav1.ConditionStatus, observedGeneration int64, transition metav1.Time) listenerPreviousStatus {
		return listenerPreviousStatus{
			creationTimestamp: created,
			programmed: metav1.Condition{
				Type:               string(gatewayv1.ListenerConditionProgrammed),
				Status:             status,
				Reason:             string(gatewayv1.ListenerReasonInvalid),
				ObservedGeneration: observedGeneration,
				LastTransitionTime: transition,
			},
			generation:    generation,
			hasProgrammed: true,
		}
	}

	t.Run("a fresh True is preserved", func(t *testing.T) {
		condition, ok := previous(metav1.ConditionTrue, generation, metav1.NewTime(created.Add(time.Hour))).freshProgrammed()

		require.True(t, ok)
		assert.Equal(t, metav1.ConditionTrue, condition.Status)
	})

	t.Run("a fresh False is discarded", func(t *testing.T) {
		_, ok := previous(metav1.ConditionFalse, generation, metav1.NewTime(created.Add(time.Hour))).freshProgrammed()

		assert.False(t, ok, "False describes the listener while it was invalid")
	})

	t.Run("Unknown is discarded", func(t *testing.T) {
		_, ok := previous(metav1.ConditionUnknown, generation, metav1.NewTime(created.Add(time.Hour))).freshProgrammed()

		assert.False(t, ok)
	})

	t.Run("another generation is discarded", func(t *testing.T) {
		_, ok := previous(metav1.ConditionTrue, generation-1, metav1.NewTime(created.Add(time.Hour))).freshProgrammed()

		assert.False(t, ok, "the resource moved, so the condition may no longer hold")
	})

	t.Run("a condition older than the resource is discarded", func(t *testing.T) {
		_, ok := previous(metav1.ConditionTrue, generation, metav1.NewTime(created.Add(-time.Hour))).freshProgrammed()

		assert.False(t, ok)
	})
}
