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
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/contract"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// UnpublishedKind classifies why a VirtualListener port cannot be reported
// Programmed. The zero value is invalid so an unset entry is not mistaken for
// a retryable failure.
type UnpublishedKind int

const (
	// UnpublishedConfirmedMissing is a port the Service is confirmed not to
	// carry (e.g. a failed patch). It downgrades an existing Programmed=True.
	UnpublishedConfirmedMissing UnpublishedKind = iota + 1
	// UnpublishedUnconfirmed is a Service state that could not be read (a list
	// failure): the port may still be published, so an already Programmed=True
	// listener at the same generation is retained.
	UnpublishedUnconfirmed
	// UnpublishedPermanentFailure is an error retrying cannot fix (e.g. a
	// reserved-port collision or an invalid API request). It does not arm the
	// retry timer.
	UnpublishedPermanentFailure
)

// UnpublishedPort explains why a VirtualListener port cannot be reported
// Programmed: the Gateway Service that must carry it does not hold it, or
// could not be confirmed to hold it.
type UnpublishedPort struct {
	err  error
	port int32
	kind UnpublishedKind
}

// NewUnpublishedPort builds an UnpublishedPort. A nil err is replaced with a
// generic error so an entry always carries a reason.
func NewUnpublishedPort(port int32, err error, kind UnpublishedKind) UnpublishedPort {
	if err == nil {
		err = errors.New("unknown Service port publication error")
	}
	return UnpublishedPort{port: port, err: err, kind: kind}
}

// Error returns the failure that kept the port off the Service.
func (p UnpublishedPort) Error() error { return p.err }

// PortNumber returns the numeric Service port the VirtualListener asked for.
func (p UnpublishedPort) PortNumber() int32 { return p.port }

// Kind returns the publication failure classification.
func (p UnpublishedPort) Kind() UnpublishedKind { return p.kind }

// Valid reports whether the port carries a recognized publication kind.
func (p UnpublishedPort) Valid() bool {
	return p.kind >= UnpublishedConfirmedMissing && p.kind <= UnpublishedPermanentFailure
}

// Transient reports an unconfirmed Service state.
func (p UnpublishedPort) Transient() bool { return p.kind == UnpublishedUnconfirmed }

// Permanent reports an error retrying cannot fix.
func (p UnpublishedPort) Permanent() bool { return p.kind == UnpublishedPermanentFailure }

// Retryable reports whether retrying may resolve the failure.
func (p UnpublishedPort) Retryable() bool {
	return p.kind == UnpublishedConfirmedMissing || p.kind == UnpublishedUnconfirmed
}

// Merge combines two failures for the same listener port reported by different
// Services. Errors are joined; the more severe kind wins (permanent failure >
// confirmed missing > unconfirmed), so a permanent failure is never downgraded
// to retryable. Mismatched non-zero ports keep p's port; callers merge failures
// for one listener port.
func (p UnpublishedPort) Merge(other UnpublishedPort) UnpublishedPort {
	port := p.port
	if port == 0 {
		port = other.port
	}
	kind := p.kind
	if kindRank(other.kind) > kindRank(kind) {
		kind = other.kind
	}
	return UnpublishedPort{port: port, err: errors.Join(p.err, other.err), kind: kind}
}

func kindRank(k UnpublishedKind) int {
	switch k {
	case UnpublishedPermanentFailure:
		return 3
	case UnpublishedConfirmedMissing:
		return 2
	case UnpublishedUnconfirmed:
		return 1
	default:
		return 0
	}
}

// Reason is the listener condition message for the unpublished port.
func (p UnpublishedPort) Reason() string {
	prefix := fmt.Sprintf("Gateway Service port %d", p.port)
	if p.kind == UnpublishedUnconfirmed {
		if p.err == nil {
			return prefix + " could not be confirmed published yet"
		}
		return fmt.Sprintf("%s could not be confirmed published yet: %v", prefix, p.err)
	}
	if p.err == nil {
		return prefix + " is not published"
	}
	return fmt.Sprintf("%s is not published: %v", prefix, p.err)
}

// UnpublishedPorts maps a VirtualListener name to why the Gateway Service that
// must carry its port does not hold it, or could not be confirmed to hold it.
// The key is the listener's VirtualListenerName, so two VirtualListeners
// sharing a port number stay distinct. A listener on such a port cannot be
// newly reported Programmed, since traffic to the Gateway address would not
// reach it.
type UnpublishedPorts map[VirtualListenerName]UnpublishedPort

// RequiresRetry reports whether any unpublished port holds a retryable failure.
func (p UnpublishedPorts) RequiresRetry() bool {
	for _, port := range p {
		if port.Retryable() {
			return true
		}
	}
	return false
}

// Hold returns the unpublished port entry for a VirtualListener name, if any.
func (p UnpublishedPorts) Hold(name VirtualListenerName) (UnpublishedPort, bool) {
	if p == nil {
		return UnpublishedPort{}, false
	}
	hold, ok := p[name]
	return hold, ok
}

// Equal compares two publication maps by listener identity, port, kind, and
// error text. A nil map and an empty map compare equal.
func (p UnpublishedPorts) Equal(other UnpublishedPorts) bool {
	if len(p) != len(other) {
		return false
	}
	for name, a := range p {
		b, ok := other[name]
		if !ok {
			return false
		}
		if a.port != b.port || a.kind != b.kind || errText(a.err) != errText(b.err) {
			return false
		}
	}
	return true
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ObservedOwner and ObservedGenerationsByOwner are part of the Gate/applier diff
// contract; they are declared in the leaf contract package so the contract does
// not depend on the tree.
type (
	ObservedOwner              = contract.ObservedOwner
	ObservedGenerationsByOwner = contract.ObservedGenerationsByOwner
)

// ListenerFeedbackMode selects how UpdateListenerProgrammedConditions treats
// an existing Unknown condition.
type ListenerFeedbackMode int

const (
	// ListenerFeedbackApply stamps the result of the current apply cycle.
	ListenerFeedbackApply ListenerFeedbackMode = iota
	// ListenerFeedbackReplay re-stamps remembered outcomes when Gateway
	// Service port publication changes; it skips listeners whose condition is
	// Unknown at the outcome's generation (a newer apply is in flight).
	ListenerFeedbackReplay
)

// UpdateListenerProgrammedConditions stamps the Programmed condition of every listener whose
// declaring resource was programmed in this apply cycle, with the generation of that
// resource.
//
// Each listener answers to the resource that declares it -- the Gateway for its own
// listeners, the ListenerSet for the entries it contributed. The generation to report, and
// the one the staleness guard compares, is therefore the owner's: a ListenerSet and its
// parent Gateway have unrelated generation counters, and stamping an entry with the
// Gateway's would publish an observedGeneration belonging to a resource that does not carry
// the condition.
//
// applyErr takes precedence over unpublished: a failed apply reports the apply error as
// NotProgrammable. Otherwise a listener whose port is in unpublished is reported
// Programmed=False (PortNotPublished) rather than Pending, so the frontend builder does
// not treat the unchanged frontend as needing another apply. A transient unpublished port
// (the Service state could not be read) leaves a listener already Programmed=True at the
// same generation untouched when applyErr is nil; a confirmed missing port downgrades it.
// In ListenerFeedbackReplay mode, a listener whose condition is Unknown at the outcome's
// generation is left for its own apply result.
//
// Thread-safe: acquires the GateTree write lock.
//
// It takes a logger because it is the one condition writer with nowhere to put a
// failure: it either writes the Programmed condition or leaves the previous one
// alone, so a problem building that condition would otherwise leave no trace at
// all.
func (t *GateTree) UpdateListenerProgrammedConditions(logger *slog.Logger, observed ObservedGenerationsByOwner, applyErr error, unpublished UnpublishedPorts, mode ListenerFeedbackMode) {
	t.stampListenerProgrammedConditions(logger, observed, applyErr, unpublished, mode == ListenerFeedbackReplay)
}

func (t *GateTree) stampListenerProgrammedConditions(logger *slog.Logger, observed ObservedGenerationsByOwner, applyErr error, unpublished UnpublishedPorts, skipPending bool) {
	ownercheck.Check(ownercheck.GateTree)
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(observed) == 0 {
		// Nothing was programmed: no listener owes a condition, and the roll-ups the verdict
		// pass took are still true.
		return
	}

	for owner, observedGen := range observed {
		// Resolve what the owner declares rather than walking the tree: the observed owners
		// are the frontends this apply wrote, a handful, while the tree holds every Gateway
		// the controller serves.
		t.forEachListenerDeclaredBy(owner, func(listener *Listener) {
			// If the Listener was not accepted, then it was not Programmed.
			if !listener.Valid {
				return
			}

			newCond, err := listenerProgrammedCondition(listener, observedGen, applyErr, unpublished)
			if err != nil {
				// Leaving the existing condition alone is still the safe answer -- it says
				// Pending, the truth of an unconfirmed apply, where a zero-valued condition
				// would publish the empty Reason the API server rejects. But this path
				// deliberately writes nothing, so unlike the checks it has no status to carry
				// the gap: a listener would sit on Pending for ever with no trace anywhere.
				// The log is the only channel left, and this is a programming error -- the
				// verdict reported here is a constant of the conditions package -- so it is
				// worth an error level.
				logger.LogAttrs(context.Background(), slog.LevelError,
					"Cannot report the HAProxy apply result on a listener",
					logging.LogAttrKey(owner.Key),
					logging.LogAttrError(err),
				)
				return
			}

			// Both sides describe the same declaring resource: BuildConditions stamps a
			// listener with its Gateway's or ListenerSet's generation, and the apply
			// reports that same owner. A result older than the condition already
			// published describes a spec that moved since.
			if existing, exists := listener.Conditions.GetCondition(newCond.Type); exists {
				if observedGen < existing.ObservedGeneration {
					return // stale: a newer result already set this condition
				}
				if skipPending && existing.Status == metav1.ConditionUnknown &&
					existing.ObservedGeneration == observedGen {
					return // a newer configuration cycle is waiting for its apply result
				}
				// A listener already published Programmed=True at this generation was confirmed
				// when its port was published. Only a transient failure to read the Service
				// keeps it: a confirmed missing port downgrades it.
				if hold, held := unpublished.Hold(listener.VirtualListenerName); held && hold.Transient() &&
					applyErr == nil && existing.Status == metav1.ConditionTrue &&
					existing.ObservedGeneration == observedGen {
					return
				}
			}
			listener.Conditions[newCond.Type] = newCond
		})
	}

	// The entries a ListenerSet publishes roll up the conditions just stamped, so the
	// roll-up has to be taken again: the one the verdict pass left was computed before the
	// apply, and publishing it now would report the Pending the apply has answered.
	t.refreshListenerSetVerdicts()
}

// ApplyConfirmedPortHolds downgrades listeners currently carrying
// Programmed=True at their owner's generation when their VirtualListener port
// is in unpublished and the hold is confirmed missing or a permanent failure.
// It runs every batch and covers the preserved-True case (for example a
// restart with an unchanged HAProxy configuration or a listener rebuild): the
// preserved True proves HAProxy programmed the listener, but the Gateway
// Service is confirmed to be missing the port. It returns the owners whose
// listeners were downgraded.
func (t *GateTree) ApplyConfirmedPortHolds(ctx context.Context, logger *slog.Logger, unpublished UnpublishedPorts) ObservedGenerationsByOwner {
	ownercheck.Check(ownercheck.GateTree)
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(unpublished) == 0 {
		return nil
	}

	changed := make(ObservedGenerationsByOwner)
	hold := func(listener *Listener, owner ObservedOwner, ownerGen int64) {
		if !listener.Valid {
			return
		}
		portHold, held := unpublished.Hold(listener.VirtualListenerName)
		if !held || portHold.Transient() {
			return
		}
		existing, exists := listener.programmedCondition()
		if !exists || existing.Status != metav1.ConditionTrue || existing.ObservedGeneration != ownerGen {
			return
		}
		newCond, err := listenerProgrammedCondition(listener, ownerGen, nil, unpublished)
		if err != nil {
			logger.LogAttrs(ctx, slog.LevelError,
				"Cannot report a Gateway Service port hold on a listener",
				logging.LogAttrKey(owner.Key),
				logging.LogAttrError(err),
			)
			return
		}
		listener.Conditions[newCond.Type] = newCond
		changed[owner] = ownerGen
	}

	for gwKey, treeGw := range t.Gateways {
		if treeGw == nil || treeGw.K8sResource == nil || treeGw.GatewayForIngress {
			continue
		}
		ownerGen := treeGw.K8sResource.GetGeneration()
		for _, listener := range treeGw.Listeners {
			if listener.FromListenerSet() {
				continue
			}
			hold(listener, ObservedOwner{Kind: OwnerKindGateway, Key: gwKey}, ownerGen)
		}
	}
	for lsKey, treeLs := range t.ListenerSets {
		if treeLs == nil || treeLs.K8sResource == nil {
			continue
		}
		gwKey, namesGateway := parentGatewayKey(treeLs.K8sResource)
		if !namesGateway {
			continue
		}
		ownerGen := treeLs.K8sResource.GetGeneration()
		forEachListenerDeclaredByListenerSet(t.Gateways[gwKey], lsKey, func(listener *Listener) {
			hold(listener, ObservedOwner{Kind: OwnerKindListenerSet, Key: lsKey}, ownerGen)
		})
	}
	if len(changed) == 0 {
		return nil
	}
	t.refreshListenerSetVerdicts()
	return changed
}

// forEachListenerDeclaredBy calls fn for every listener the owner declares: a Gateway's own
// listeners, or the entries a ListenerSet contributed to its parent's merged list.
//
// Reading the owner's listeners rather than scanning the tree is what keeps the feedback
// proportional to what was programmed -- the observed owners are the frontends the apply
// wrote, while the tree holds every Gateway the controller serves.
func (t *GateTree) forEachListenerDeclaredBy(owner ObservedOwner, fn func(*Listener)) {
	if owner.Kind == OwnerKindListenerSet {
		treeLs := t.ListenerSets[owner.Key]
		if treeLs == nil || treeLs.K8sResource == nil {
			return
		}
		gwKey, namesGateway := parentGatewayKey(treeLs.K8sResource)
		if !namesGateway {
			return
		}
		forEachListenerDeclaredByListenerSet(t.Gateways[gwKey], owner.Key, fn)
		return
	}

	treeGw := t.Gateways[owner.Key]
	if treeGw == nil {
		return
	}
	for _, listener := range treeGw.Listeners {
		if listener.FromListenerSet() {
			continue
		}
		fn(listener)
	}
}

// RLockFeedbackView acquires a read lock on the GateTree and returns the collections the
// apply feedback resolves its observed owners against. The caller must call
// RUnlockFeedbackView when done reading.
//
// Both maps under one lock: taking a second read lock while the first is held can deadlock
// against a waiting writer, so the pair comes back together.
func (t *GateTree) RLockFeedbackView() (map[types.NamespacedName]*Gateway, map[types.NamespacedName]*ListenerSet) {
	t.mu.RLock()
	return t.Gateways, t.ListenerSets
}

// RUnlockFeedbackView releases the read lock acquired by RLockFeedbackView.
func (t *GateTree) RUnlockFeedbackView() {
	t.mu.RUnlock()
}

// listenerProgrammedCondition builds the Programmed condition an apply cycle owes a
// listener, in that listener's own vocabulary.
//
// An entry's condition is published in its ListenerSet's status and spelled with the entry
// type and reason; a Gateway listener's with the Gateway's. The spelling is what the
// listener already knows about itself -- the same table the checks go through -- so the
// verdict is rendered through conditionsFor rather than through a constructor that would
// fix the Gateway vocabulary for every listener.
func listenerProgrammedCondition(listener *Listener, observedGen int64, applyErr error, unpublished UnpublishedPorts) (generic.Condition, error) {
	verdict := conditions.VerdictProgrammed
	msg := ""
	switch {
	case applyErr != nil:
		verdict = conditions.VerdictNotProgrammable
		msg = applyErr.Error()
	default:
		if hold, held := unpublished.Hold(listener.VirtualListenerName); held {
			verdict = conditions.VerdictPortNotPublished
			msg = hold.Reason()
		}
	}
	// Current MaxLength of the Message field in a Condition is 32768 characters.
	// Truncate if necessary to avoid issues with Kubernetes API rejections.
	const maxLen = 32768
	if len(msg) > maxLen {
		msg = msg[:maxLen]
	}

	rendered := listener.conditionsFor(verdict, msg)
	for _, condition := range rendered {
		condition.ObservedGeneration = observedGen
		return condition, nil
	}
	return generic.Condition{}, fmt.Errorf("no condition rendered for verdict %s", verdict)
}
