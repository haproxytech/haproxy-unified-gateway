// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tree

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/go-openapi/strfmt"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/protocols"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// FrontendPolicyAttachment is the one configuration selected for a physical
// frontend. It survives in the VirtualListener snapshot so CR-only changes are
// compared against the previous cycle rather than lost as unchanged listeners.
type FrontendPolicyAttachment struct {
	FrontendCR           *v3.Frontend
	PolicyKey            types.NamespacedName
	RuleName             gatewayv1.SectionName
	configurationOutcome frontendPolicyConfigurationOutcome
}

// MarshalJSON and UnmarshalJSON keep the remembered outcome in the JSON copy that
// VirtualListener.DeepCopy builds. The outcome is unexported so that only the
// constructors below can set it, and encoding/json would otherwise drop it: the copy
// would claim the configuration was never reported, and the next cycle would
// republish Pending for a frontend that is serving fine.
func (attachment FrontendPolicyAttachment) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		FrontendCR            *v3.Frontend                     `json:"FrontendCR"`
		PolicyKey             types.NamespacedName             `json:"PolicyKey"`
		RuleName              gatewayv1.SectionName            `json:"RuleName"`
		ApplicationState      frontendPolicyConfigurationState `json:"ApplicationState"`
		ApplicationFailureMsg string                           `json:"ApplicationFailure,omitempty"`
	}{
		FrontendCR: attachment.FrontendCR, PolicyKey: attachment.PolicyKey, RuleName: attachment.RuleName,
		ApplicationState:      attachment.configurationOutcome.state,
		ApplicationFailureMsg: attachment.configurationOutcome.failureMessage,
	})
}

// UnmarshalJSON mirrors MarshalJSON.
func (attachment *FrontendPolicyAttachment) UnmarshalJSON(data []byte) error {
	var decoded struct {
		FrontendCR            *v3.Frontend                     `json:"FrontendCR"`
		PolicyKey             types.NamespacedName             `json:"PolicyKey"`
		RuleName              gatewayv1.SectionName            `json:"RuleName"`
		ApplicationState      frontendPolicyConfigurationState `json:"ApplicationState"`
		ApplicationFailureMsg string                           `json:"ApplicationFailure,omitempty"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*attachment = FrontendPolicyAttachment{
		FrontendCR: decoded.FrontendCR, PolicyKey: decoded.PolicyKey, RuleName: decoded.RuleName,
		configurationOutcome: frontendPolicyConfigurationOutcome{
			state:          decoded.ApplicationState,
			failureMessage: decoded.ApplicationFailureMsg,
		},
	}
	return nil
}

// frontendPolicyConfigurationOutcome is what is known about the configuration a
// policy selected, for one VirtualListener. It holds exactly one state, so "applied"
// and "failed" cannot both be true: a boolean and a message carried side by side
// would leave that fourth combination representable and meaningless, and nothing
// would say which one wins.
//
// The two failures are kept apart because they send the reader to different places:
// a configuration that could not be built points at the Frontend CR, while one the
// commit or the reload rejected points at HAProxy.
type frontendPolicyConfigurationOutcome struct {
	failureMessage string
	state          frontendPolicyConfigurationState
}

// frontendPolicyConfigurationState is the state of a configuration a policy selected.
type frontendPolicyConfigurationState int

const (
	// frontendPolicyConfigurationNotReportedYet is the state of a configuration no
	// attempt was made for within this process: a fresh attachment, or a restart,
	// typically. What the object already published is then the only evidence of what
	// happened. Nothing else sets it: an absent error is not an outcome.
	frontendPolicyConfigurationNotReportedYet frontendPolicyConfigurationState = iota
	// frontendPolicyConfigurationApplied means the configuration was committed and
	// HAProxy accepted it.
	frontendPolicyConfigurationApplied
	// frontendPolicyConfigurationNotBuildable means the selected Frontend CR could
	// not be composed into a valid frontend model, so nothing was submitted.
	frontendPolicyConfigurationNotBuildable
	// frontendPolicyConfigurationRejected means the composed configuration was
	// submitted and the commit or the reload refused it.
	frontendPolicyConfigurationRejected
)

// frontendPolicyConfigurationOutcomeAfterApply turns the result of an apply into the
// outcome to remember. A nil error is the success outcome, not the absence of one:
// callers only report attempts they made.
func frontendPolicyConfigurationOutcomeAfterApply(applicationError error) frontendPolicyConfigurationOutcome {
	if applicationError == nil {
		return frontendPolicyConfigurationOutcome{state: frontendPolicyConfigurationApplied}
	}
	return frontendPolicyConfigurationOutcome{
		state: frontendPolicyConfigurationRejected, failureMessage: applicationError.Error(),
	}
}

// frontendPolicyConfigurationOutcomeAfterBuildFailure turns a failure to compose the
// frontend model into the outcome to remember. It is not an application failure: no
// configuration was submitted, so the message explains what the Frontend CR cannot
// express rather than what HAProxy refused.
//
// buildFailure must not be nil: reporting a composition failure without the failure
// itself states a refusal nothing justifies, so callers reject an absent failure before
// asking for an outcome.
func frontendPolicyConfigurationOutcomeAfterBuildFailure(buildFailure error) frontendPolicyConfigurationOutcome {
	return frontendPolicyConfigurationOutcome{
		state: frontendPolicyConfigurationNotBuildable, failureMessage: buildFailure.Error(),
	}
}

// frontendPolicyProgrammedConditionFor renders the Programmed condition reporting one
// outcome on a policy status. Both the resolution and the post-apply publication go
// through it, so the reasons and messages the policy exposes have a single source.
func frontendPolicyProgrammedConditionFor(
	outcome frontendPolicyConfigurationOutcome, policyGeneration int64,
) metav1.Condition {
	condition := metav1.Condition{
		Type: "Programmed", Status: metav1.ConditionUnknown, Reason: "Pending",
		Message:            "Waiting for the frontend configuration to be applied",
		ObservedGeneration: policyGeneration, LastTransitionTime: metav1.Now(),
	}
	switch outcome.state {
	case frontendPolicyConfigurationApplied:
		condition.Status, condition.Reason = metav1.ConditionTrue, "Programmed"
		condition.Message = "The selected frontend configuration is applied"
	case frontendPolicyConfigurationNotBuildable, frontendPolicyConfigurationRejected:
		// Both are refusals, and neither means "not applied yet". The reason tells the
		// reader which side refused: the Frontend CR (nothing was submitted) or HAProxy.
		condition.Status = metav1.ConditionFalse
		condition.Message = outcome.failureMessage
		condition.Reason = "InvalidConfiguration"
		if outcome.state == frontendPolicyConfigurationRejected {
			condition.Reason = "ApplicationFailed"
		}
	case frontendPolicyConfigurationNotReportedYet:
		// Pending as built above: nothing has been attempted for this configuration.
	}
	return condition
}

// frontendPolicyTargetResult identifies one target's status within the selected policy.
type frontendPolicyTargetResult struct {
	ruleIndex     int
	ancestorIndex int
}

// frontendPolicyStatusTargets records where the outcome of one VirtualListener has to be
// published: the policy snapshot the resolution built, and the ancestor of each rule
// target that consumes it. Holding the policy here is what lets a publisher write
// without looking the policy up again -- the attachment only carries its key, and the
// key alone cannot say whether the policy is still part of this tree.
type frontendPolicyStatusTargets struct {
	policy  *v3.FrontendPolicy
	targets []frontendPolicyTargetResult
}

// resolveFrontendPolicyForVirtualListeners runs after listener aggregation and
// before the VirtualListener equality check. It never arbitrates by map order:
// rules are visited in spec order and the first applicable configuration wins.
func (b *VirtualListenerBuilderImpl) resolveFrontendPolicyForVirtualListeners() {
	previouslyResolvedPolicies := b.GateTree.FrontendPolicies
	b.GateTree.FrontendPolicies = make(map[types.NamespacedName]*v3.FrontendPolicy)
	b.GateTree.frontendPolicyStatusTargetsByVirtualListener = make(map[string]*frontendPolicyStatusTargets)
	// Stop publishing acceptance for a policy that HugConf no longer selects.
	for policyKey := range previouslyResolvedPolicies {
		if policy := b.ClusterStore.FrontendPolicies[policyKey]; policy != nil {
			b.GateTree.FrontendPolicies[policyKey] = policy.DeepCopy()
			b.GateTree.FrontendPolicies[policyKey].Status = v3.FrontendPolicyStatus{}
		}
	}
	b.scheduleClearanceOfPoliciesThisProcessNeverResolved(previouslyResolvedPolicies)
	if b.FrontendPolicyKey == nil {
		return
	}
	policy := b.ClusterStore.FrontendPolicies[*b.FrontendPolicyKey]
	if policy == nil {
		if b.Logger != nil {
			b.Logger.Warn("FrontendPolicy selected by HugConf is not present in the controller store", "policy", b.FrontendPolicyKey.String())
		}
		return
	}
	resolvedPolicy := policy.DeepCopy()
	// The status is recomputed, not carried: only what the object already says for
	// this spec generation is trusted, so a restart does not republish Pending for
	// an outcome the previous process already recorded.
	publishedProgrammed := previouslyPublishedProgrammedConditions(policy.Status, policy.Generation, b.ControllerName)
	resolvedPolicy.Status = v3.FrontendPolicyStatus{}
	b.GateTree.FrontendPolicies[*b.FrontendPolicyKey] = resolvedPolicy
	for ruleIndex, rule := range resolvedPolicy.Spec.Rules {
		resolvedPolicy.Status.Rules = append(resolvedPolicy.Status.Rules, v3.FrontendPolicyRuleStatus{Name: rule.Name})
		frontendNamespace := policy.Namespace
		if rule.FrontendRef.Namespace != nil {
			frontendNamespace = string(*rule.FrontendRef.Namespace)
		}
		frontendKey := types.NamespacedName{Namespace: frontendNamespace, Name: string(rule.FrontendRef.Name)}
		frontendCR := b.ClusterStore.FrontendCRs[frontendKey]
		expanded, failures, declaredTargets := b.expandFrontendPolicyRuleTargets(policy.Namespace, rule)
		// PolicyStatus permits at most 16 ancestors per rule. Refuse the rule as a
		// whole rather than truncating a selector's expansion silently.
		if len(expanded)+len(failures) > 16 {
			for _, ancestor := range declaredTargets {
				b.appendFrontendPolicyTargetStatus(resolvedPolicy, ruleIndex, ancestor, false, "TooManyAncestors",
					"The rule expands beyond 16 listener results; split it into smaller rules")
			}
			continue
		}
		for _, failure := range failures {
			b.appendFrontendPolicyTargetStatus(resolvedPolicy, ruleIndex, failure.ancestor, false, failure.reason, failure.message)
		}
		if frontendCR == nil {
			for _, target := range expanded {
				b.appendFrontendPolicyTargetStatus(resolvedPolicy, ruleIndex, target.ancestor, false, "FrontendCRNotFound",
					fmt.Sprintf("Frontend %s is not present in the controller store", frontendKey.String()))
			}
			continue
		}
		for _, target := range expanded {
			b.applyFrontendPolicyToListener(resolvedPolicy, ruleIndex, target, frontendCR, frontendKey, publishedProgrammed)
		}
	}
	preserveFrontendPolicyTransitionTimes(resolvedPolicy, previouslyResolvedPolicies[types.NamespacedName{Namespace: policy.Namespace, Name: policy.Name}], policy)
}

// scheduleClearanceOfPoliciesThisProcessNeverResolved adds, to the snapshots the
// status writer publishes, every policy that still carries this controller's verdict
// but is not part of the cycle: one it does not remember having resolved, and that
// HugConf does not select any more.
//
// The memory of what was resolved is what normally clears a deselection, and it is
// exactly what a restart does not have. A selection removed or replaced while the
// process was down would otherwise leave the former policy advertising the acceptance
// and application of a configuration that no longer exists -- indefinitely, because no
// later cycle recovers that memory either.
//
// Only policies that hold an ancestor of this controller are scheduled: one this
// instance never spoke about owes it nothing, and an empty snapshot would be a
// comment on a resource it did not touch.
func (b *VirtualListenerBuilderImpl) scheduleClearanceOfPoliciesThisProcessNeverResolved(
	previouslyResolvedPolicies map[types.NamespacedName]*v3.FrontendPolicy,
) {
	for policyKey, policy := range b.ClusterStore.FrontendPolicies {
		if _, known := previouslyResolvedPolicies[policyKey]; known {
			continue
		}
		if b.FrontendPolicyKey != nil && policyKey == *b.FrontendPolicyKey {
			continue
		}
		if !frontendPolicyStatusCarriesAncestorsOfController(policy.Status, b.ControllerName) {
			continue
		}
		if b.Logger != nil {
			b.Logger.LogAttrs(context.Background(), slog.LevelInfo,
				"Clearing the frontend policy status of a policy this process never resolved",
				logging.LogAttrKey(policyKey))
		}
		clearance := policy.DeepCopy()
		clearance.Status = v3.FrontendPolicyStatus{}
		b.GateTree.FrontendPolicies[policyKey] = clearance
	}
}

// frontendPolicyStatusCarriesAncestorsOfController reports whether a stored policy
// status holds at least one ancestor published by this controller.
func frontendPolicyStatusCarriesAncestorsOfController(status v3.FrontendPolicyStatus, controllerName string) bool {
	for _, rule := range status.Rules {
		for _, ancestor := range rule.Ancestors {
			if string(ancestor.ControllerName) == controllerName {
				return true
			}
		}
	}
	return false
}

// frontendPolicyExpandedTarget is one listener a rule must reach, however the rule
// designated it: by name, or through the namespace the resource lives in.
type frontendPolicyExpandedTarget struct {
	ancestor   gatewayv1.ParentReference
	targetKind gatewayv1.Kind
	targetKey  types.NamespacedName
}

// frontendPolicyTargetFailure is a declared target a rule cannot reach at all. It
// is reported once, on the declared ancestor, instead of once per listener.
type frontendPolicyTargetFailure struct {
	ancestor gatewayv1.ParentReference
	reason   string
	message  string
}

// frontendPolicyListenerIdentity identifies one listener, to keep a rule from
// reaching the same listener twice when a namespace selector overlaps an
// explicitly designated resource of that namespace.
type frontendPolicyListenerIdentity struct {
	targetKind   gatewayv1.Kind
	targetKey    types.NamespacedName
	listenerName gatewayv1.SectionName
}

// expandFrontendPolicyRuleTargets turns a rule's declarations into the listeners
// it designates. A namespace selector is expanded over the Gateways and
// ListenerSets of that namespace which this instance manages, in a deterministic
// order so the published status does not churn between cycles.
//
// Failing declarations are returned separately: they carry the reason and the
// ancestor they must be reported on, and must not reserve a frontend.
func (b *VirtualListenerBuilderImpl) expandFrontendPolicyRuleTargets(
	policyNamespace string, rule v3.FrontendPolicyRule,
) (expanded []frontendPolicyExpandedTarget, failures []frontendPolicyTargetFailure, declaredTargets []gatewayv1.ParentReference) {
	seen := make(map[frontendPolicyListenerIdentity]struct{})

	for _, target := range rule.TargetRefs {
		targetNamespace := policyNamespace
		if target.Namespace != nil {
			targetNamespace = string(*target.Namespace)
		}
		targetKey := types.NamespacedName{Namespace: targetNamespace, Name: string(target.Name)}
		ancestor := gatewayv1.ParentReference{
			Group: new(target.Group), Kind: new(target.Kind), Namespace: new(gatewayv1.Namespace(targetNamespace)),
			Name: target.Name, SectionName: target.SectionName,
		}
		declaredTargets = append(declaredTargets, ancestor)

		listenerNames, refusalReason, refusalMessage := b.frontendPolicyTargetListenerNames(target, targetKey)
		if refusalReason != "" {
			failures = append(failures, frontendPolicyTargetFailure{ancestor: ancestor, reason: refusalReason, message: refusalMessage})
			continue
		}
		for _, listenerName := range listenerNames {
			identity := frontendPolicyListenerIdentity{targetKind: target.Kind, targetKey: targetKey, listenerName: listenerName}
			if _, duplicate := seen[identity]; duplicate {
				continue
			}
			seen[identity] = struct{}{}
			listenerAncestor := ancestor
			listenerAncestor.SectionName = new(listenerName)
			expanded = append(expanded, frontendPolicyExpandedTarget{
				ancestor: listenerAncestor, targetKind: target.Kind, targetKey: targetKey,
			})
		}
	}

	for _, targetNamespace := range rule.TargetNamespaces {
		// A selector that matches nothing is reported on the namespace itself: it
		// designates no Gateway or ListenerSet that could carry a listener status.
		selectorAncestor := gatewayv1.ParentReference{
			Group: new(gatewayv1.Group("")), Kind: new(gatewayv1.Kind("Namespace")),
			Name: gatewayv1.ObjectName(targetNamespace),
		}
		declaredTargets = append(declaredTargets, selectorAncestor)

		candidates := b.frontendPolicyTargetsInNamespace(string(targetNamespace))
		if len(candidates) == 0 {
			failures = append(failures, frontendPolicyTargetFailure{
				ancestor: selectorAncestor, reason: "NoTargets",
				message: fmt.Sprintf("Namespace %q declares no Gateway or ListenerSet managed by this instance", targetNamespace),
			})
			continue
		}
		for _, candidate := range candidates {
			listenerNames, refusalReason, refusalMessage := b.frontendPolicyListenerNamesFor(candidate.targetKind, candidate.key)
			if refusalReason != "" {
				failures = append(failures, frontendPolicyTargetFailure{
					ancestor: gatewayv1.ParentReference{
						Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: new(candidate.targetKind),
						Namespace: new(gatewayv1.Namespace(candidate.key.Namespace)), Name: gatewayv1.ObjectName(candidate.key.Name),
					},
					reason: refusalReason, message: refusalMessage,
				})
				continue
			}
			for _, listenerName := range listenerNames {
				identity := frontendPolicyListenerIdentity{targetKind: candidate.targetKind, targetKey: candidate.key, listenerName: listenerName}
				if _, duplicate := seen[identity]; duplicate {
					continue
				}
				seen[identity] = struct{}{}
				expanded = append(expanded, frontendPolicyExpandedTarget{
					ancestor: gatewayv1.ParentReference{
						Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: new(candidate.targetKind),
						Namespace: new(gatewayv1.Namespace(candidate.key.Namespace)), Name: gatewayv1.ObjectName(candidate.key.Name),
						SectionName: new(listenerName),
					},
					targetKind: candidate.targetKind, targetKey: candidate.key,
				})
			}
		}
	}

	return expanded, failures, declaredTargets
}

// frontendPolicyTargetCandidate is one resource a namespace selector reaches.
type frontendPolicyTargetCandidate struct {
	targetKind gatewayv1.Kind
	key        types.NamespacedName
}

// frontendPolicyTargetsInNamespace lists the Gateways and ListenerSets of one
// namespace that this instance is responsible for, sorted by kind then by name.
// The order matters: it becomes the order of the published ancestors, and a map
// iteration order would rewrite the status of an unchanged policy on every cycle.
//
// Membership is decided before anything else, because a namespace also holds
// resources of other controllers. Counting those would let a Gateway we never
// serve consume the rule's sixteen results, and a rule refused for that reason
// withdraws the configuration of the listeners we do serve. A resource of ours
// that refuses the attachment still counts: it owes a diagnostic on its own
// status, and its entries are then refused per listener.
func (b *VirtualListenerBuilderImpl) frontendPolicyTargetsInNamespace(namespace string) []frontendPolicyTargetCandidate {
	var candidates []frontendPolicyTargetCandidate
	for key, treeGateway := range b.GateTree.Gateways {
		if key.Namespace == namespace && treeGateway.isManaged() {
			candidates = append(candidates, frontendPolicyTargetCandidate{targetKind: "Gateway", key: key})
		}
	}
	for key, treeListenerSet := range b.GateTree.ListenerSets {
		if key.Namespace == namespace && treeListenerSet.IsAttachmentReported() {
			candidates = append(candidates, frontendPolicyTargetCandidate{targetKind: "ListenerSet", key: key})
		}
	}
	slices.SortFunc(candidates, func(first, second frontendPolicyTargetCandidate) int {
		if byKind := strings.Compare(string(first.targetKind), string(second.targetKind)); byKind != 0 {
			return byKind
		}
		if byNamespace := strings.Compare(first.key.Namespace, second.key.Namespace); byNamespace != 0 {
			return byNamespace
		}
		return strings.Compare(first.key.Name, second.key.Name)
	})
	return candidates
}

// applyFrontendPolicyToListener selects the configuration for one listener, and
// reports the outcome on that listener's ancestor.
func (b *VirtualListenerBuilderImpl) applyFrontendPolicyToListener(
	policy *v3.FrontendPolicy, ruleIndex int, target frontendPolicyExpandedTarget,
	frontendCR *v3.Frontend, frontendKey types.NamespacedName,
	publishedProgrammed map[publishedConditionKey]metav1.Condition,
) {
	listenerName := gatewayv1.SectionName("")
	if target.ancestor.SectionName != nil {
		listenerName = *target.ancestor.SectionName
	}
	virtualListener := b.virtualListenerForPolicyTarget(target.targetKind, target.targetKey, listenerName)
	if virtualListener == nil {
		b.appendFrontendPolicyTargetStatus(policy, ruleIndex, target.ancestor, false, "ListenerNotAccepted",
			"The listener does not contribute to a valid VirtualListener managed by this instance")
		return
	}
	if refusal := frontendConfigurationIncompatibility(frontendCR, virtualListener); refusal != "" {
		b.appendFrontendPolicyTargetStatus(policy, ruleIndex, target.ancestor, false, "IncompatibleConfiguration", refusal)
		return
	}
	selected := virtualListener.FrontendPolicyAttachment
	if selected != nil && (selected.FrontendCR.Namespace != frontendKey.Namespace || selected.FrontendCR.Name != frontendKey.Name) {
		b.appendFrontendPolicyTargetStatus(policy, ruleIndex, target.ancestor, false, "Conflicted",
			fmt.Sprintf("VirtualListener %s already uses Frontend %s/%s selected by earlier rule %q",
				virtualListener.Name, selected.FrontendCR.Namespace, selected.FrontendCR.Name, selected.RuleName))
		return
	}
	if selected == nil {
		virtualListener.FrontendPolicyAttachment = &FrontendPolicyAttachment{
			PolicyKey: types.NamespacedName{Namespace: policy.Namespace, Name: policy.Name},
			RuleName:  policy.Spec.Rules[ruleIndex].Name, FrontendCR: frontendCR.DeepCopy(),
		}
	}
	previousListener := b.GateTree.PreviousVirtualListeners[virtualListener.Name]
	// An outcome describes one configuration, not one listener: a Frontend CR
	// change, or a rule now selecting another CR, makes every previous result
	// describe something else. Answering for the new configuration on the strength
	// of the old one would publish Programmed=True before it was applied, so the
	// carry-over and the published fallback below are both refused in that case.
	previousConfigurationStillSelected := previousListener == nil ||
		frontendPolicyConfigurationsEqual(virtualListener.FrontendPolicyAttachment, previousListener.FrontendPolicyAttachment)
	if previousListener != nil && previousConfigurationStillSelected {
		virtualListener.FrontendPolicyAttachment.configurationOutcome = previousListener.FrontendPolicyAttachment.configurationOutcome
	}
	ancestorIndex := b.appendFrontendPolicyTargetStatus(policy, ruleIndex, target.ancestor, true, "Accepted",
		fmt.Sprintf("Frontend %s selected for VirtualListener %s", frontendKey.String(), virtualListener.Name))
	if ancestorIndex < 0 {
		return
	}
	statusTargets := b.GateTree.frontendPolicyStatusTargetsByVirtualListener[virtualListener.Name]
	if statusTargets == nil {
		statusTargets = &frontendPolicyStatusTargets{policy: policy}
		b.GateTree.frontendPolicyStatusTargetsByVirtualListener[virtualListener.Name] = statusTargets
	}
	for _, recorded := range statusTargets.targets {
		if recorded.ruleIndex == ruleIndex && recorded.ancestorIndex == ancestorIndex {
			return
		}
	}
	statusTargets.targets = append(statusTargets.targets, frontendPolicyTargetResult{ruleIndex: ruleIndex, ancestorIndex: ancestorIndex})
	condition := frontendPolicyProgrammedConditionFor(
		virtualListener.FrontendPolicyAttachment.configurationOutcome, policy.Generation,
	)
	if condition.Status == metav1.ConditionUnknown && previousConfigurationStillSelected {
		// This process has no outcome for the listener -- after a restart, typically.
		// What the object already published for this generation is the only evidence
		// left. It is reused only when this cycle found no configuration change to
		// explain: with one, the stored condition describes the previous content and
		// says nothing about the one about to be applied.
		if published, ok := publishedProgrammed[publishedConditionKey{
			rule: policy.Status.Rules[ruleIndex].Name, ancestor: parentReferenceKey(target.ancestor),
		}]; ok {
			condition = published
			condition.ObservedGeneration = policy.Generation
		}
	}
	apimeta.SetStatusCondition(&policy.Status.Rules[ruleIndex].Ancestors[ancestorIndex].Conditions, condition)
}

func (b *VirtualListenerBuilderImpl) frontendPolicyTargetListenerNames(
	target v3.FrontendPolicyTargetReference, targetKey types.NamespacedName,
) (listenerNames []gatewayv1.SectionName, refusalReason, refusalMessage string) {
	if target.Group != gatewayv1.GroupName {
		return nil, "UnsupportedTarget", "Only gateway.networking.k8s.io targets are supported"
	}
	listenerNames, refusalReason, refusalMessage = b.frontendPolicyListenerNamesFor(target.Kind, targetKey)
	if refusalReason != "" {
		return nil, refusalReason, refusalMessage
	}
	if target.SectionName != nil {
		if !slices.Contains(listenerNames, *target.SectionName) {
			return nil, "SectionNotFound", fmt.Sprintf("Listener %q does not exist on %s %s", *target.SectionName, target.Kind, targetKey.String())
		}
		listenerNames = []gatewayv1.SectionName{*target.SectionName}
	}
	return listenerNames, "", ""
}

// frontendPolicyListenerNamesFor returns the listeners a Gateway or a ListenerSet
// declares in its own spec, in declaration order. Entries contributed to a
// Gateway by a separate ListenerSet are reached through that ListenerSet, never
// through its parent.
func (b *VirtualListenerBuilderImpl) frontendPolicyListenerNamesFor(
	targetKind gatewayv1.Kind, targetKey types.NamespacedName,
) (listenerNames []gatewayv1.SectionName, refusalReason, refusalMessage string) {
	switch targetKind {
	case "Gateway":
		gateway := b.ClusterStore.Gateways[targetKey]
		if gateway == nil {
			return nil, "GatewayNotFound", fmt.Sprintf("Gateway %s is not present in the controller store", targetKey.String())
		}
		for _, listener := range gateway.Spec.Listeners {
			listenerNames = append(listenerNames, listener.Name)
		}
	case "ListenerSet":
		listenerSet := b.ClusterStore.ListenerSets[targetKey]
		if listenerSet == nil {
			return nil, "ListenerSetNotFound", fmt.Sprintf("ListenerSet %s is not present in the controller store", targetKey.String())
		}
		for _, listener := range listenerSet.Spec.Listeners {
			listenerNames = append(listenerNames, listener.Name)
		}
	default:
		return nil, "UnsupportedTarget", "Only Gateway and ListenerSet targets are supported"
	}
	return listenerNames, "", ""
}

func (b *VirtualListenerBuilderImpl) virtualListenerForPolicyTarget(
	targetKind gatewayv1.Kind, targetKey types.NamespacedName, listenerName gatewayv1.SectionName,
) *VirtualListener {
	for _, virtualListener := range b.GateTree.VirtualListeners {
		for _, listener := range virtualListener.Listeners {
			if listener.OwnerKind == targetKind && listener.Key().OwnerKey() == targetKey && listener.Name() == listenerName {
				return virtualListener
			}
		}
	}
	return nil
}

func frontendConfigurationIncompatibility(frontendCR *v3.Frontend, virtualListener *VirtualListener) string {
	httpMode := virtualListener.ProtocolCategory == protocols.ProtocolCategorySecure || virtualListener.ProtocolCategory == protocols.ProtocolCategoryInsecure
	if !httpMode && (len(frontendCR.Spec.HTTPRequestRuleList) != 0 || len(frontendCR.Spec.HTTPResponseRuleList) != 0 || len(frontendCR.Spec.HTTPAfterResponseRuleList) != 0) {
		return "HTTP rules cannot be applied to a TCP-mode frontend"
	}
	expectedMode := "tcp"
	if httpMode {
		expectedMode = "http"
	}
	if frontendCR.Spec.Mode != "" && frontendCR.Spec.Mode != expectedMode {
		return fmt.Sprintf("The CR requests mode %q but the listener requires %q", frontendCR.Spec.Mode, expectedMode)
	}
	configuration := frontendCR.DeepCopy().Spec.Frontend
	configuration.Name, configuration.Mode, configuration.Binds = "frontend-policy-validation", expectedMode, nil
	if err := configuration.Validate(strfmt.Default); err != nil {
		return err.Error()
	}
	return ""
}

func (b *VirtualListenerBuilderImpl) appendFrontendPolicyTargetStatus(
	policy *v3.FrontendPolicy, ruleIndex int, ancestor gatewayv1.ParentReference,
	accepted bool, reason, message string,
) int {
	ancestors := &policy.Status.Rules[ruleIndex].Ancestors
	if len(*ancestors) >= 16 {
		return -1
	}
	// The same target can be written with an omitted namespace or its explicit
	// local namespace. CEL cannot read metadata.namespace; catch that alias here.
	for ancestorIndex := range *ancestors {
		if parentReferencesEqual((*ancestors)[ancestorIndex].AncestorRef, ancestor) {
			return ancestorIndex
		}
	}
	conditionStatus := metav1.ConditionFalse
	if accepted {
		conditionStatus = metav1.ConditionTrue
	}
	*ancestors = append(*ancestors, gatewayv1.PolicyAncestorStatus{
		AncestorRef: ancestor, ControllerName: gatewayv1.GatewayController(b.ControllerName),
		Conditions: []metav1.Condition{{
			Type: "Accepted", Status: conditionStatus, Reason: reason,
			Message: message, ObservedGeneration: policy.Generation, LastTransitionTime: metav1.Now(),
		}},
	})
	return len(*ancestors) - 1
}

// PrepareFrontendPolicyProgrammedConditionsAfterApply records, for the VirtualListeners
// the applied diff set carried, whether the commit and the reload accepted their
// configuration, and writes that on the Programmed condition of every rule target
// consuming them. The outcome is remembered on the attachment too, so the next cycle
// compares against it instead of losing it as an unchanged listener. The policy
// snapshots are copied by the status updater, so no asynchronous writer retains
// mutable tree state.
func (t *GateTree) PrepareFrontendPolicyProgrammedConditionsAfterApply(
	virtualListenerNames []string,
	generations map[types.NamespacedName]int64,
	applicationError error,
) {
	ownercheck.Check(ownercheck.GateTree)
	t.prepareFrontendPolicyProgrammedConditions(
		virtualListenerNames, generations, frontendPolicyConfigurationOutcomeAfterApply(applicationError),
	)
}

// prepareFrontendPolicyProgrammedConditions remembers an outcome on each named
// VirtualListener, and publishes it on the status of the policies that selected it.
// A non-nil generations map scopes the write to the spec the result submitted: a
// policy whose generation moved since is left for the current cycle to report.
func (t *GateTree) prepareFrontendPolicyProgrammedConditions(
	virtualListenerNames []string,
	generations map[types.NamespacedName]int64,
	outcome frontendPolicyConfigurationOutcome,
) {
	for _, virtualListenerName := range virtualListenerNames {
		virtualListener := t.VirtualListeners[virtualListenerName]
		if virtualListener == nil || virtualListener.FrontendPolicyAttachment == nil {
			continue
		}
		virtualListener.FrontendPolicyAttachment.configurationOutcome = outcome
		statusTargets := t.frontendPolicyStatusTargetsByVirtualListener[virtualListenerName]
		if statusTargets == nil {
			// No rule target of this listener is reported, so there is nothing to write:
			// the outcome is remembered above and carried by the next cycle.
			continue
		}
		for _, target := range statusTargets.targets {
			if generations != nil {
				key := types.NamespacedName{Namespace: statusTargets.policy.Namespace, Name: statusTargets.policy.Name}
				if generation, recorded := generations[key]; !recorded || generation != statusTargets.policy.Generation {
					continue
				}
			}
			apimeta.SetStatusCondition(
				&statusTargets.policy.Status.Rules[target.ruleIndex].Ancestors[target.ancestorIndex].Conditions,
				frontendPolicyProgrammedConditionFor(outcome, statusTargets.policy.Generation),
			)
		}
	}
}

// PrepareFrontendPolicyStatusForConfigurationBuildFailure writes both conditions of
// every rule target consuming the named VirtualListener: Accepted=False because the
// selected Frontend CR cannot be composed with the generated routing rules, and
// Programmed=False with the same reason, because no configuration was submitted. It
// therefore never reports an application failure, which would send the reader looking
// at HAProxy for a decision it was never asked to make.
func (t *GateTree) PrepareFrontendPolicyStatusForConfigurationBuildFailure(virtualListenerName string, buildError error) {
	if buildError == nil {
		// The function reports a failure, so it needs one. An absent failure is not a
		// state of the configuration: it is a caller that has nothing to report.
		return
	}
	statusTargets := t.frontendPolicyStatusTargetsByVirtualListener[virtualListenerName]
	if statusTargets == nil {
		return
	}
	outcome := frontendPolicyConfigurationOutcomeAfterBuildFailure(buildError)
	t.prepareFrontendPolicyProgrammedConditions([]string{virtualListenerName}, nil, outcome)
	for _, target := range statusTargets.targets {
		apimeta.SetStatusCondition(
			&statusTargets.policy.Status.Rules[target.ruleIndex].Ancestors[target.ancestorIndex].Conditions,
			metav1.Condition{
				Type: "Accepted", Status: metav1.ConditionFalse,
				Reason: "InvalidConfiguration", Message: outcome.failureMessage,
				ObservedGeneration: statusTargets.policy.Generation, LastTransitionTime: metav1.Now(),
			},
		)
	}
}

// publishedConditionKey identifies the condition a policy published for one target:
// a rule name, and the ancestor it was reported on.
type publishedConditionKey struct {
	rule     gatewayv1.SectionName
	ancestor string
}

// previouslyPublishedProgrammedConditions keeps the Programmed condition the stored
// status carries for the spec generation being resolved. A condition stamped for an
// older generation describes a previous spec and is dropped: the outcome it reports
// says nothing about what the current spec asks for.
//
// This is what keeps a restart from republishing Pending on a policy whose
// configuration the previous process already applied: the recomputation has no
// memory of the outcome, but the object does, and that memory is current as long as
// the generation did not move.
func previouslyPublishedProgrammedConditions(
	stored v3.FrontendPolicyStatus, generation int64, controllerName string,
) map[publishedConditionKey]metav1.Condition {
	published := make(map[publishedConditionKey]metav1.Condition)
	for _, storedRule := range stored.Rules {
		for _, storedAncestor := range storedRule.Ancestors {
			// A policy is shared with other controllers of the same name and target.
			// Their verdict describes their own application, not ours: taking it would
			// republish someone else's success under our controllerName.
			if string(storedAncestor.ControllerName) != controllerName {
				continue
			}
			for _, condition := range storedAncestor.Conditions {
				if condition.Type != "Programmed" || condition.ObservedGeneration != generation {
					continue
				}
				published[publishedConditionKey{
					rule: storedRule.Name, ancestor: parentReferenceKey(storedAncestor.AncestorRef),
				}] = condition
			}
		}
	}
	return published
}

// parentReferenceKey renders a parent reference as a comparable key. A nil field is
// rendered empty, which is enough for equality: two references that differ only by
// an unset field name the same object.
func parentReferenceKey(reference gatewayv1.ParentReference) string {
	group, kind, namespace, sectionName := "", "", "", ""
	if reference.Group != nil {
		group = string(*reference.Group)
	}
	if reference.Kind != nil {
		kind = string(*reference.Kind)
	}
	if reference.Namespace != nil {
		namespace = string(*reference.Namespace)
	}
	if reference.SectionName != nil {
		sectionName = string(*reference.SectionName)
	}
	return strings.Join([]string{group, kind, namespace, string(reference.Name), sectionName}, "|")
}

func parentReferencesEqual(first, second gatewayv1.ParentReference) bool {
	return parentReferenceKey(first) == parentReferenceKey(second)
}

func preserveFrontendPolicyTransitionTimes(policy, previousSnapshot, storedPolicy *v3.FrontendPolicy) {
	previous := storedPolicy
	if previousSnapshot != nil && previousSnapshot.UID == policy.UID {
		previous = previousSnapshot
	}
	for ruleIndex := range policy.Status.Rules {
		ruleStatus := &policy.Status.Rules[ruleIndex]
		for ancestorIndex := range ruleStatus.Ancestors {
			ancestor := &ruleStatus.Ancestors[ancestorIndex]
			for _, oldRule := range previous.Status.Rules {
				if oldRule.Name != ruleStatus.Name {
					continue
				}
				for _, oldAncestor := range oldRule.Ancestors {
					if oldAncestor.ControllerName != ancestor.ControllerName || !parentReferencesEqual(oldAncestor.AncestorRef, ancestor.AncestorRef) {
						continue
					}
					for conditionIndex := range ancestor.Conditions {
						condition := &ancestor.Conditions[conditionIndex]
						old := apimeta.FindStatusCondition(oldAncestor.Conditions, condition.Type)
						if old != nil && old.Status == condition.Status {
							condition.LastTransitionTime = old.LastTransitionTime
						}
					}
				}
			}
		}
	}
}
