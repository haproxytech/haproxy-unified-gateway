// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/hugservice"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func newPortReadinessClient(t *testing.T, svc *corev1.Service, failures *int) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if *failures > 0 {
				*failures = *failures - 1
				return errors.New("injected service patch failure")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
}

func newPortReadinessHandler(c client.Client, gatetree *tree.GateTree) *eventHandlerImpl {
	return &eventHandlerImpl{
		hugServiceReconciler: hugservice.New(c, "app.kubernetes.io/name", "hug", slog.New(slog.DiscardHandler)),
		statusUpdater:        &countingStatusUpdater{},
		logger:               slog.New(slog.DiscardHandler),
		treeBuilder:          GateTreeBuilder{ControllerStore: &tree.ControllerStore{GateTree: gatetree}},
		resultsReady:         make(chan struct{}, 1),
		config:               GateTreeConfig{ApplyResultChannel: make(chan diffs.HaproxyConfResult)},
	}
}

// A listener whose Gateway Service port patch failed must not be reported
// Programmed=True: the apply feedback keeps it Programmed=False with the port
// reason, and flips it to Programmed once the retried patch publishes the port.
// The batch tail drives reconcile -> drain -> republish in production order.
func TestListenerIsNotProgrammedWhileServicePortPatchFails(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type:  corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{{Name: "stat", Port: 31024, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31024)}},
		},
	}
	failures := 2
	c := newPortReadinessClient(t, svc, &failures)

	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 3,
		},
		Valid: true,
	}
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}

	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{
		Name: "tcp_9300", Port: 9300, Listeners: []*tree.Listener{listener},
	}

	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()
	updater, ok := h.statusUpdater.(*countingStatusUpdater)
	require.True(t, ok)
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}

	// Batch 1: the Service patch fails, no apply result has arrived yet.
	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.Contains(t, h.portPublication, tree.VirtualListenerName("tcp_9300"))
	require.Equal(t, 0, updater.published, "no owner has an outcome to republish yet")

	// Batch 2: the Service patch fails again with the same publication (no
	// change), and the apply result arrives in the drain.
	h.pendingResults = []diffs.HaproxyConfResult{{
		ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 3},
	}}
	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.Contains(t, h.portPublication, tree.VirtualListenerName("tcp_9300"))
	require.Equal(t, 1, updater.published, "only the drain dispatches; unchanged publication does not republish")
	require.Equal(t, int64(3), updater.feedback.ObservedGenerationsByOwner[owner])

	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	programmed, ok := listener.Conditions.GetCondition(programmedType)
	require.True(t, ok, "the apply feedback must stamp the listener")
	assert.Equal(t, metav1.ConditionFalse, programmed.Status,
		"a listener whose Service port is not published cannot be Programmed")
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
	assert.Equal(t, "Gateway Service port 9300 is not published: patching Service controllers/hug-gw: injected service patch failure", programmed.Message)

	// Batch 3: the Service patch succeeds. The remembered apply result is
	// re-stamped without waiting for another apply.
	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.Empty(t, h.portPublication)
	require.Equal(t, 2, updater.published, "publication change republishes the remembered outcome")
	require.Equal(t, int64(3), updater.feedback.ObservedGenerationsByOwner[owner])

	programmed, ok = listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionTrue, programmed.Status,
		"once the Service port is published the listener is Programmed")

	got := &corev1.Service{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: "controllers", Name: "hug-gw"}, got))
	found := false
	for _, p := range got.Spec.Ports {
		if p.Port == 9300 {
			found = true
		}
	}
	assert.True(t, found, "the retried reconcile must patch the listener port onto the Service")
}

// A failed Service port patch must wake the event loop to retry; otherwise the
// port would stay absent until an unrelated event produced a batch.
func TestFailedServicePortPatchSchedulesARetryWakeup(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec:   corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP},
	}
	failures := 1
	c := newPortReadinessClient(t, svc, &failures)
	gatetree := tree.NewGateTree()
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{Name: "tcp_9300", Port: 9300}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()

	require.True(t, h.reconcileServicePorts(ctx, gatetree))

	select {
	case <-h.ResultsReady():
	case <-time.After(2 * time.Second):
		t.Fatal("a failed Service port patch did not schedule a retry wakeup")
	}
}

// A remembered apply outcome belongs to one resource instance: deleting and
// recreating a Gateway resets its generation, so the old outcome must be
// pruned and must not reject or overwrite the new instance's results.
func TestAppliedOutcomesAreDroppedWhenTheResourceIsRecreated(t *testing.T) {
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := func(generation int64, uid types.UID) *tree.Gateway {
		return &tree.Gateway{
			K8sResource: &gatewayv1.Gateway{
				Namespace: gwKey.Namespace, Name: gwKey.Name,
				Generation: generation, UID: uid,
			},
			Valid: true,
		}
	}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw(7, "old")
	h := newPortReadinessHandler(nil, gatetree)
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}

	h.recordAppliedOutcome(context.Background(), gatetree, owner, 7, nil)
	require.Equal(t, int64(7), h.appliedOutcomes[owner].generation)

	// Recreate the Gateway: same name, new UID, generation back to 1.
	gatetree.Gateways[gwKey] = gw(1, "new")
	h.pruneAppliedOutcomes(gatetree)
	require.Empty(t, h.appliedOutcomes, "the outcome of the deleted instance must be pruned")

	// A stale result for the old generation does not belong to this instance.
	h.recordAppliedOutcome(context.Background(), gatetree, owner, 7, nil)
	require.Empty(t, h.appliedOutcomes)

	// The new instance's result is accepted.
	h.recordAppliedOutcome(context.Background(), gatetree, owner, 1, nil)
	require.Contains(t, h.appliedOutcomes, owner)
	require.Equal(t, int64(1), h.appliedOutcomes[owner].generation)
	require.Equal(t, types.UID("new"), h.appliedOutcomes[owner].uid)
}

// After a restart with an unchanged HAProxy configuration no apply result is
// remembered, but a preserved Programmed=True listener must still be
// downgraded when its Gateway Service port is confirmed missing. Once the port
// is published the remembered success restores Programmed=True without a new
// apply.
func TestPreservedProgrammedListenerIsHeldWhenServicePortIsMissing(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec:   corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP},
	}
	failures := 1
	c := newPortReadinessClient(t, svc, &failures)

	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 3, UID: "gw-uid",
		},
		Valid: true,
	}
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions: generic.Conditions{
			programmedType: {
				Type: programmedType, Status: metav1.ConditionTrue,
				Reason:             string(gatewayv1.ListenerReasonProgrammed),
				Message:            "Listener is programmed in Haproxy",
				ObservedGeneration: 3,
			},
		},
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{
		Name: "tcp_9300", Port: 9300, Listeners: []*tree.Listener{listener},
	}

	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()
	require.Empty(t, h.appliedOutcomes)

	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.Contains(t, h.portPublication, tree.VirtualListenerName("tcp_9300"))

	programmed, ok := listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionFalse, programmed.Status,
		"a preserved Programmed=True listener must yield to a confirmed missing Service port")
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
	require.Contains(t, h.appliedOutcomes,
		tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey},
		"the preserved success is remembered for recovery")

	// Next batch: the Service patch succeeds and publishes the port.
	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.Empty(t, h.portPublication)

	programmed, ok = listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionTrue, programmed.Status,
		"publishing the port restores the preserved Programmed=True without another apply")
}

// A failed stale-port-removal patch must arm a retry, even when every
// VirtualListener port is already published and listener status is unchanged.
func TestFailedStalePortRemovalSchedulesARetryWakeup(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{
				{Name: "tcp-9300", Port: 9300, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(9300)},
				{Name: "stale", Port: 9999, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(9999)},
			},
		},
	}
	failures := 1
	c := newPortReadinessClient(t, svc, &failures)
	gatetree := tree.NewGateTree()
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{Name: "tcp_9300", Port: 9300}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()

	require.False(t, h.reconcileServicePorts(ctx, gatetree),
		"no listener port is missing, so the publication set did not change")
	require.Empty(t, h.portPublication)

	select {
	case <-h.ResultsReady():
	case <-time.After(2 * time.Second):
		t.Fatal("a failed stale-port removal did not schedule a retry wakeup")
	}
}

// The port retry wakes the loop with a doubling delay capped at maxDelay,
// resets on clear, and a cancelled context suppresses the wakeup. The test
// observes wakeups with short injected delays instead of timer internals.
func TestPortRetryBackoffCapsResetsAndHonoursCancellation(t *testing.T) {
	ctx := context.Background()
	h := newPortReadinessHandler(nil, tree.NewGateTree())
	defer h.clearPortRetry()
	h.portRetry.initialDelay = 5 * time.Millisecond
	h.portRetry.maxDelay = 10 * time.Millisecond

	waitWakeup := func() {
		t.Helper()
		select {
		case <-h.ResultsReady():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for the retry wakeup")
		}
	}

	// First arm, then re-arm after each wakeup: delay doubles 5ms -> 10ms and
	// caps at 10ms.
	h.schedulePortRetry(ctx)
	waitWakeup()
	h.schedulePortRetry(ctx)
	waitWakeup()
	h.schedulePortRetry(ctx)
	waitWakeup()

	h.clearPortRetry()
	h.schedulePortRetry(ctx)
	waitWakeup()

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	h.clearPortRetry()
	h.schedulePortRetry(cancelled)
	select {
	case <-h.ResultsReady():
		t.Fatal("a cancelled context must not wake the event loop for a retry")
	case <-time.After(50 * time.Millisecond):
	}
}

// Outcomes are ordered by generation, a lower generation is ignored, and a
// ListenerSet owner is recorded and pruned like a Gateway.
func TestAppliedOutcomeOrderingAndListenerSetOwner(t *testing.T) {
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	lsKey := types.NamespacedName{Namespace: "tenant", Name: "ls"}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 7, UID: "gw-uid",
		},
		Valid: true,
	}
	gatetree.ListenerSets[lsKey] = &tree.ListenerSet{
		K8sResource: &gatewayv1.ListenerSet{
			Namespace: lsKey.Namespace, Name: lsKey.Name, Generation: 5, UID: "ls-uid",
		},
	}
	h := newPortReadinessHandler(nil, gatetree)
	gwOwner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}
	lsOwner := tree.ObservedOwner{Kind: tree.OwnerKindListenerSet, Key: lsKey}

	h.recordAppliedOutcome(context.Background(), gatetree, lsOwner, 5, nil)
	require.Contains(t, h.appliedOutcomes, lsOwner, "a ListenerSet owner resolves through the ListenerSets map")

	h.recordAppliedOutcome(context.Background(), gatetree, gwOwner, 7, nil)
	h.recordAppliedOutcome(context.Background(), gatetree, gwOwner, 6, errors.New("stale"))
	require.Equal(t, int64(7), h.appliedOutcomes[gwOwner].generation)
	require.NoError(t, h.appliedOutcomes[gwOwner].err, "a lower generation must not overwrite a newer outcome")

	// A remembered outcome ahead of the live resource generation is pruned.
	h.appliedOutcomes[gwOwner] = appliedOwnerOutcome{generation: 8, uid: "gw-uid"}
	h.pruneAppliedOutcomes(gatetree)
	require.NotContains(t, h.appliedOutcomes, gwOwner)
	require.Contains(t, h.appliedOutcomes, lsOwner, "a matching ListenerSet outcome is kept")
}

// A permanent Service patch failure does not arm the retry timer.
func TestPermanentServicePortFailureDoesNotScheduleARetry(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec:   corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return apierrors.NewBadRequest("bad port request")
		},
	}).Build()
	gatetree := tree.NewGateTree()
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{Name: "tcp_9300", Port: 9300}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()

	require.True(t, h.reconcileServicePorts(ctx, gatetree))
	require.Contains(t, h.portPublication, tree.VirtualListenerName("tcp_9300"))
	require.True(t, h.portPublication["tcp_9300"].Permanent())

	h.portRetry.mu.Lock()
	timer := h.portRetry.timer
	h.portRetry.mu.Unlock()
	require.Nil(t, timer, "a permanent failure must not arm the retry timer")
}

// Dropping a remembered outcome that cannot belong to the live resource is
// logged, not silent.
func TestDroppedAppliedOutcomeIsLogged(t *testing.T) {
	var buf bytes.Buffer
	h := &eventHandlerImpl{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	gatetree := tree.NewGateTree()
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}

	h.recordAppliedOutcome(context.Background(), gatetree, owner, 1, nil)
	require.Contains(t, buf.String(), "owner absent from the tree")

	gatetree.Gateways[gwKey] = &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 1,
		},
	}
	buf.Reset()
	h.recordAppliedOutcome(context.Background(), gatetree, owner, 2, nil)
	require.Contains(t, buf.String(), "earlier resource instance")
}

// A publication change and a drained apply result in the same batch produce a
// single feedback status dispatch, not one from each path.
func TestPublicationChangeAndDrainedResultDispatchOnce(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{
				{Name: "tcp-9300", Port: 9300, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(9300)},
			},
		},
	}
	failures := 0
	c := newPortReadinessClient(t, svc, &failures)
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 3,
		},
		Valid: true,
	}
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{
		Name: "tcp_9300", Port: 9300, Listeners: []*tree.Listener{listener},
	}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()
	updater, ok := h.statusUpdater.(*countingStatusUpdater)
	require.True(t, ok)
	// Previous batch had the port held; this batch publishes it and drains a result.
	h.portPublication = tree.UnpublishedPorts{"tcp_9300": tree.NewUnpublishedPort(9300, errors.New("previous"), tree.UnpublishedConfirmedMissing)}
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}
	h.pendingResults = []diffs.HaproxyConfResult{{
		ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 3},
	}}

	h.syncServicePortsAndFeedback(ctx, gatetree)

	require.Empty(t, h.portPublication)
	require.Equal(t, 1, updater.published, "one feedback dispatch for the batch")
	require.Equal(t, int64(3), updater.feedback.ObservedGenerationsByOwner[owner])
}

// An in-flight apply result for a deleted or recreated resource must not stamp
// its replacement: the live resource generation and UID filter it out before
// any listener condition is written.
func TestStaleApplyResultDoesNotStampReplacementResource(t *testing.T) {
	ctx := context.Background()
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	pending := generic.Condition{
		Type: programmedType, Status: metav1.ConditionUnknown,
		Reason:             string(gatewayv1.ListenerReasonPending),
		Message:            "Listener is pending Haproxy programmation",
		ObservedGeneration: 1,
	}
	newGateway := func() (*tree.Gateway, *tree.Listener, *tree.GateTree) {
		gw := &tree.Gateway{
			K8sResource: &gatewayv1.Gateway{
				Namespace: gwKey.Namespace, Name: gwKey.Name,
				Generation: 1, UID: "new-uid",
			},
			Valid: true,
		}
		listener := &tree.Listener{
			K8sGatewayListener: &gatewayv1.Listener{
				Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
			},
			Conditions: generic.Conditions{
				programmedType: pending,
			},
			VirtualListenerName: "tcp_9300",
			OwnerKind:           tree.OwnerKindGateway,
			Valid:               true,
		}
		gw.Listeners = []*tree.Listener{listener}
		gatetree := tree.NewGateTree()
		gatetree.Gateways[gwKey] = gw
		return gw, listener, gatetree
	}
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}

	t.Run("generation ahead of the live resource", func(t *testing.T) {
		_, listener, gatetree := newGateway()
		h := newPortReadinessHandler(nil, gatetree)
		h.pendingResults = []diffs.HaproxyConfResult{{
			ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 5},
		}}

		h.drainApplyResults(ctx)

		programmed, ok := listener.Conditions.GetCondition(programmedType)
		require.True(t, ok)
		assert.Equal(t, metav1.ConditionUnknown, programmed.Status)
		assert.Empty(t, h.appliedOutcomes)
	})

	t.Run("UID of a previous resource instance", func(t *testing.T) {
		_, listener, gatetree := newGateway()
		h := newPortReadinessHandler(nil, gatetree)
		h.pendingResults = []diffs.HaproxyConfResult{{
			ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 1},
			ObservedUIDsByOwner:        map[tree.ObservedOwner]types.UID{owner: "old-uid"},
		}}

		h.drainApplyResults(ctx)

		programmed, ok := listener.Conditions.GetCondition(programmedType)
		require.True(t, ok)
		assert.Equal(t, metav1.ConditionUnknown, programmed.Status)
		assert.Empty(t, h.appliedOutcomes)
	})

	t.Run("matching UID stamps the listener", func(t *testing.T) {
		_, listener, gatetree := newGateway()
		h := newPortReadinessHandler(nil, gatetree)
		h.pendingResults = []diffs.HaproxyConfResult{{
			ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 1},
			ObservedUIDsByOwner:        map[tree.ObservedOwner]types.UID{owner: "new-uid"},
		}}

		h.drainApplyResults(ctx)

		programmed, ok := listener.Conditions.GetCondition(programmedType)
		require.True(t, ok)
		assert.Equal(t, metav1.ConditionTrue, programmed.Status)
		require.Contains(t, h.appliedOutcomes, owner)
	})
}

// A confirmed port hold must be re-enforced after a listener rebuild even when
// the publication failure is unchanged, both before the ordinary status pass
// and in the batch tail.
func TestConfirmedPortHoldIsReenforcedAfterListenerRebuild(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec:   corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP},
	}
	failures := 2
	c := newPortReadinessClient(t, svc, &failures)
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 3, UID: "gw-uid",
		},
		Valid: true,
	}
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	preserved := generic.Condition{
		Type: programmedType, Status: metav1.ConditionTrue,
		Reason:             string(gatewayv1.ListenerReasonProgrammed),
		Message:            "Listener is programmed in Haproxy",
		ObservedGeneration: 3,
	}
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions: generic.Conditions{
			programmedType: preserved,
		},
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{
		Name: "tcp_9300", Port: 9300, Listeners: []*tree.Listener{listener},
	}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()

	h.syncServicePortsAndFeedback(ctx, gatetree)
	programmed, ok := listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	require.Equal(t, metav1.ConditionFalse, programmed.Status)

	// A listener rebuild restores the preserved True; the pre-status pass must
	// downgrade it again without a publication change.
	listener.Conditions[programmedType] = preserved
	h.enforcePortHolds(context.Background(), gatetree)
	programmed, ok = listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionFalse, programmed.Status,
		"pre-status hold enforcement must downgrade a rebuilt preserved True")

	// The batch tail enforces the hold again even when publication is unchanged.
	listener.Conditions[programmedType] = preserved
	h.syncServicePortsAndFeedback(ctx, gatetree)
	programmed, ok = listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionFalse, programmed.Status,
		"an unchanged publication failure must keep enforcing the hold")
}

// Recording an outcome for a recreated resource replaces the old-UID outcome
// even without a prior prune, and ignores a lower generation from the same UID.
func TestRecordAppliedOutcomeUIDMismatchAndOrdering(t *testing.T) {
	ctx := context.Background()
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: "infra", Name: "gw", Generation: 1, UID: "new-uid",
		},
	}
	h := newPortReadinessHandler(nil, gatetree)
	h.appliedOutcomes = map[tree.ObservedOwner]appliedOwnerOutcome{
		owner: {generation: 7, uid: "old-uid"},
	}

	require.True(t, h.recordAppliedOutcome(ctx, gatetree, owner, 1, nil))
	require.Equal(t, types.UID("new-uid"), h.appliedOutcomes[owner].uid)
	require.Equal(t, int64(1), h.appliedOutcomes[owner].generation)

	require.False(t, h.recordAppliedOutcome(ctx, gatetree, owner, 0, errors.New("older")))
	require.Equal(t, int64(1), h.appliedOutcomes[owner].generation, "a lower generation is ignored")
	require.NoError(t, h.appliedOutcomes[owner].err)
}

// pruneAppliedOutcomes drops an outcome whose owner is absent from the tree.
func TestPruneAppliedOutcomesDropsDeletedResource(t *testing.T) {
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}
	gatetree := tree.NewGateTree()
	h := newPortReadinessHandler(nil, gatetree)
	h.appliedOutcomes = map[tree.ObservedOwner]appliedOwnerOutcome{
		owner: {generation: 1, uid: "gone"},
	}

	h.pruneAppliedOutcomes(gatetree)

	require.Empty(t, h.appliedOutcomes)
}

// A publication change with no remembered owners dispatches nothing.
func TestPublicationChangeWithoutOwnersDispatchesNothing(t *testing.T) {
	h := newPortReadinessHandler(nil, tree.NewGateTree())
	updater, ok := h.statusUpdater.(*countingStatusUpdater)
	require.True(t, ok)

	h.applyBatchFeedback(context.Background(), true)

	require.Equal(t, 0, updater.published)
}

// A dropped feedback status write re-arms the wake-up so the next batch
// republishes the same outcome.
func TestDroppedFeedbackStatusSchedulesRetry(t *testing.T) {
	ctx := context.Background()
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: "infra", Name: "gw", Generation: 1, UID: "uid",
		},
		Valid: true,
	}
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{
				{Name: "stat", Port: 31024, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31024)},
				{Name: "metrics", Port: 31060, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31060)},
			},
		},
	}
	failures := 0
	h := newPortReadinessHandler(newPortReadinessClient(t, svc, &failures), gatetree)
	defer h.clearPortRetry()
	updater, ok := h.statusUpdater.(*countingStatusUpdater)
	require.True(t, ok)
	updater.dropUpdates = 1
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}
	h.pendingResults = []diffs.HaproxyConfResult{{
		ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 1},
	}}

	h.applyBatchFeedback(ctx, true)
	require.True(t, h.feedbackPending, "a dropped feedback write is retried")
	h.portRetry.mu.Lock()
	require.NotNil(t, h.portRetry.timer)
	h.portRetry.mu.Unlock()

	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.False(t, h.feedbackPending)
	require.Equal(t, 1, updater.published, "the retried feedback is accepted")
	programmed, ok := listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionTrue, programmed.Status)
}

// NewEventHandlerImpl wires the Service reconciler, status updater and wake
// channel that the port-readiness path depends on.
func TestNewEventHandlerImplWiresPortReadiness(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, gatewayv1.Install(scheme))
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	cfg := GateTreeConfig{
		K8sClient:          k8sClient,
		K8sReader:          k8sClient,
		BaseLogger:         logger,
		ExtractGVK:         utilsk8s.NewExtractGKV(scheme, logger),
		HugServiceLabelKey: "app.kubernetes.io/name",
		HugServiceLabelVal: "hug",
	}

	h := NewEventHandlerImpl(store.NewClusterStore(), cfg, haproxy.HaproxyConfMgrParams{}, structured.NewStructuredConf())

	impl, ok := h.(*eventHandlerImpl)
	require.True(t, ok)
	require.NotNil(t, impl.hugServiceReconciler)
	require.NotNil(t, impl.statusUpdater)
	require.NotNil(t, impl.resultsReady)
}

// A confirmed missing-port hold must survive a subsequent unconfirmed Service
// read (list failure) so a rebuilt listener with preserved Programmed=True is
// still downgraded.
func TestConfirmedHoldSurvivesUnconfirmedRead(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("list failed")
		},
	}).Build()
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 3, UID: "gw-uid",
		},
		Valid: true,
	}
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions: generic.Conditions{
			programmedType: {
				Type: programmedType, Status: metav1.ConditionTrue,
				Reason:             string(gatewayv1.ListenerReasonProgrammed),
				Message:            "Listener is programmed in Haproxy",
				ObservedGeneration: 3,
			},
		},
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{
		Name: "tcp_9300", Port: 9300, Listeners: []*tree.Listener{listener},
	}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()
	h.portPublication = tree.UnpublishedPorts{
		"tcp_9300": tree.NewUnpublishedPort(9300, errors.New("missing"), tree.UnpublishedConfirmedMissing),
	}

	h.reconcileServicePorts(ctx, gatetree)

	require.Equal(t, tree.UnpublishedConfirmedMissing, h.portPublication["tcp_9300"].Kind(),
		"an unconfirmed read must not erase a confirmed absence")
	h.enforcePortHolds(ctx, gatetree)
	programmed, ok := listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
}

// A rejected FrontendPolicy status dispatch is retried on the next batch.
func TestDroppedPolicyFeedbackSchedulesRetry(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{
				{Name: "stat", Port: 31024, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31024)},
				{Name: "metrics", Port: 31060, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31060)},
			},
		},
	}
	failures := 0
	c := newPortReadinessClient(t, svc, &failures)
	gatetree := tree.NewGateTree()
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()
	updater, ok := h.statusUpdater.(*countingStatusUpdater)
	require.True(t, ok)
	updater.dropUpdates = 1
	h.pendingResults = []diffs.HaproxyConfResult{{
		VirtualListenerNamesWithFrontendPolicy: []string{"http_8080"},
	}}

	h.applyBatchFeedback(ctx, false)
	require.True(t, h.policyFeedbackPending)
	require.False(t, h.feedbackPending, "the feedback dispatch was accepted")

	h.syncServicePortsAndFeedback(ctx, gatetree)
	require.False(t, h.policyFeedbackPending, "the retried policy dispatch is accepted")
	h.portRetry.mu.Lock()
	timer := h.portRetry.timer
	h.portRetry.mu.Unlock()
	require.Nil(t, timer, "no retry remains once both dispatches are accepted")
}

// A healthy Service reconcile must not reset the retry backoff while a
// feedback status write is still pending.
func TestFeedbackRetryBackoffIsNotResetByHealthyServiceReconcile(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{
				{Name: "stat", Port: 31024, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31024)},
				{Name: "metrics", Port: 31060, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31060)},
			},
		},
	}
	failures := 0
	c := newPortReadinessClient(t, svc, &failures)
	h := newPortReadinessHandler(c, tree.NewGateTree())
	defer h.clearPortRetry()
	h.portRetry.initialDelay = 5 * time.Millisecond
	h.portRetry.maxDelay = 100 * time.Millisecond
	h.portRetry.delay = 40 * time.Millisecond
	h.feedbackPending = true

	h.reconcileServicePorts(ctx, tree.NewGateTree())

	h.portRetry.mu.Lock()
	delay := h.portRetry.delay
	h.portRetry.mu.Unlock()
	require.Equal(t, 80*time.Millisecond, delay,
		"the backoff continues from 40ms instead of resetting to the initial delay")
}

// A fresh apply result drained in the same batch as a publication change wins
// over a remembered outcome for the same owner; the stale outcome is not
// replayed over it.
func TestFreshResultWinsOverRememberedOutcomeOnPublicationChange(t *testing.T) {
	ctx := context.Background()
	svc := &corev1.Service{
		Namespace: "controllers", Name: "hug-gw",
		Labels: map[string]string{"app.kubernetes.io/name": "hug"},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeClusterIP,
			Ports: []corev1.ServicePort{
				{Name: "stat", Port: 31024, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31024)},
				{Name: "metrics", Port: 31060, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(31060)},
			},
		},
	}
	failures := 0
	c := newPortReadinessClient(t, svc, &failures)
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	gw := &tree.Gateway{
		K8sResource: &gatewayv1.Gateway{
			Namespace: gwKey.Namespace, Name: gwKey.Name, Generation: 3, UID: "gw-uid",
		},
		Valid: true,
	}
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &tree.Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions: generic.Conditions{
			programmedType: {
				Type: programmedType, Status: metav1.ConditionFalse,
				Reason:             conditions.ListenerReasonPortNotPublished,
				Message:            "Gateway Service port 9300 is not published",
				ObservedGeneration: 3,
			},
		},
		VirtualListenerName: "tcp_9300",
		OwnerKind:           tree.OwnerKindGateway,
		Valid:               true,
	}
	gw.Listeners = []*tree.Listener{listener}
	gatetree := tree.NewGateTree()
	gatetree.Gateways[gwKey] = gw
	gatetree.VirtualListeners["tcp_9300"] = &tree.VirtualListener{
		Name: "tcp_9300", Port: 9300, Listeners: []*tree.Listener{listener},
	}
	h := newPortReadinessHandler(c, gatetree)
	defer h.clearPortRetry()
	owner := tree.ObservedOwner{Kind: tree.OwnerKindGateway, Key: gwKey}
	h.portPublication = tree.UnpublishedPorts{
		"tcp_9300": tree.NewUnpublishedPort(9300, errors.New("missing"), tree.UnpublishedConfirmedMissing),
	}
	h.appliedOutcomes = map[tree.ObservedOwner]appliedOwnerOutcome{
		owner: {generation: 3, uid: "gw-uid"},
	}
	h.pendingResults = []diffs.HaproxyConfResult{{
		Err:                        errors.New("apply failed"),
		ObservedGenerationsByOwner: diffs.ObservedGenerationsByOwner{owner: 3},
		ObservedUIDsByOwner:        map[tree.ObservedOwner]types.UID{owner: "gw-uid"},
	}}

	h.syncServicePortsAndFeedback(ctx, gatetree)

	programmed, ok := listener.Conditions.GetCondition(programmedType)
	require.True(t, ok)
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, "apply failed", programmed.Message,
		"the fresh apply error must win over the remembered success")
	require.Error(t, h.appliedOutcomes[owner].err)
}

// The retry delay doubles to its cap, and cancelling the context clears an
// armed timer and resets the delay.
func TestPortRetryDelayProgressionAndCancelWhileArmed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := newPortReadinessHandler(nil, tree.NewGateTree())
	defer h.clearPortRetry()
	h.portRetry.initialDelay = 5 * time.Millisecond
	h.portRetry.maxDelay = 10 * time.Millisecond

	h.schedulePortRetry(ctx)
	h.portRetry.mu.Lock()
	require.Equal(t, 10*time.Millisecond, h.portRetry.delay, "initial delay 5ms doubles to 10ms")
	require.NotNil(t, h.portRetry.timer)
	h.portRetry.timer.Stop()
	h.portRetry.timer = nil
	h.portRetry.mu.Unlock()

	h.schedulePortRetry(ctx)
	h.portRetry.mu.Lock()
	require.Equal(t, 10*time.Millisecond, h.portRetry.delay, "the delay caps at maxDelay")
	require.NotNil(t, h.portRetry.timer)
	h.portRetry.mu.Unlock()

	cancel()
	require.Eventually(t, func() bool {
		h.portRetry.mu.Lock()
		defer h.portRetry.mu.Unlock()
		return h.portRetry.timer == nil && h.portRetry.delay == 0
	}, time.Second, 5*time.Millisecond, "context cancellation must stop the armed timer and reset the delay")
}
