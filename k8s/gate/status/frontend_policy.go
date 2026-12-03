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

package status

import (
	"context"
	"fmt"
	"time"

	"github.com/google/go-cmp/cmp"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// PrepareFrontendPolicyStatusUpdate captures immutable snapshots before handing
// writes to the asynchronous worker. Status-only events never trigger a new
// reconciliation, because the policy controller watches generation changes.
func (s *StatusUpdaterImpl) PrepareFrontendPolicyStatusUpdate(
	frontendPolicies map[types.NamespacedName]*v3.FrontendPolicy,
) PreparedStatusUpdates {
	var writes PreparedStatusUpdates
	for policyKey, policy := range frontendPolicies {
		snapshot := policy.DeepCopy()
		params := StatusUpdateParams[*v3.FrontendPolicy]{
			Object: &v3.FrontendPolicy{}, NsName: policyKey,
			StatusPatcher: &frontendPolicyStatusPatcher{snapshot: snapshot, controllerName: gatewayv1.GatewayController(s.config.controllerName)},
			Getter:        s.config.client, StatusUpdater: s.config.client.Status(),
			Logger: s.config.logger, extractGVK: s.config.extractGVK,
			// A policy status is merged from every controller reporting on it, and the
			// merge replaces the list: a write that landed after our read would be
			// overwritten silently, so this one is refused and retried from a fresh read.
			OptimisticLock: true,
		}
		writes = append(writes, func(ctx context.Context) {
			if err := wait.ExponentialBackoffWithContext(ctx, wait.Backoff{
				Duration: 200 * time.Millisecond, Factor: 2, Jitter: 0.5, Steps: 4,
			}, TryPatchStatusFunc(params)); err != nil && ctx.Err() == nil {
				s.config.logger.ErrorContext(ctx, "Failed to publish FrontendPolicy status", "policy", policyKey.String(), "error", err)
			}
		})
	}
	return writes
}

// Bounds the FrontendPolicy CRD applies to a policy status. Merging must respect them:
// a status the API server refuses is refused as a whole, this controller's entries
// included, and retrying it cannot succeed.
const (
	maxFrontendPolicyStatusRules     = 16
	maxFrontendPolicyStatusAncestors = 16
)

type frontendPolicyStatusPatcher struct {
	snapshot       *v3.FrontendPolicy
	controllerName gatewayv1.GatewayController
}

func (patcher *frontendPolicyStatusPatcher) StatusEqual(object client.Object) (bool, error) {
	policy, ok := object.(*v3.FrontendPolicy)
	if !ok {
		return false, fmt.Errorf("expected FrontendPolicy, got %T", object)
	}
	if policy.UID != patcher.snapshot.UID || policy.Generation != patcher.snapshot.Generation {
		return true, nil // Never stamp a new occurrence or generation from a stale snapshot.
	}
	return cmp.Equal(policy.Status, patcher.statusPreservingOtherControllers(policy.Status)), nil
}

func (patcher *frontendPolicyStatusPatcher) SetStatus(object client.Object) error {
	policy, ok := object.(*v3.FrontendPolicy)
	if !ok {
		return fmt.Errorf("expected FrontendPolicy, got %T", object)
	}
	if policy.UID != patcher.snapshot.UID || policy.Generation != patcher.snapshot.Generation {
		return nil
	}
	mergedStatus := patcher.statusPreservingOtherControllers(policy.Status)
	if len(mergedStatus.Rules) > maxFrontendPolicyStatusRules {
		return fmt.Errorf("cannot publish %d rule statuses: the policy status accepts at most %d",
			len(mergedStatus.Rules), maxFrontendPolicyStatusRules)
	}
	for _, rule := range mergedStatus.Rules {
		if len(rule.Ancestors) > maxFrontendPolicyStatusAncestors {
			return fmt.Errorf("cannot publish rule %q: preserving other controllers would exceed %d ancestors",
				rule.Name, maxFrontendPolicyStatusAncestors)
		}
	}
	policy.Status = mergedStatus
	return nil
}

func (patcher *frontendPolicyStatusPatcher) statusPreservingOtherControllers(liveStatus v3.FrontendPolicyStatus) v3.FrontendPolicyStatus {
	declaredRuleNames := make(map[gatewayv1.SectionName]bool, len(patcher.snapshot.Status.Rules))
	for _, desiredRule := range patcher.snapshot.Status.Rules {
		declaredRuleNames[desiredRule.Name] = true
	}
	result := v3.FrontendPolicyStatus{}
	for _, desiredRule := range patcher.snapshot.Status.Rules {
		mergedRule := v3.FrontendPolicyRuleStatus{Name: desiredRule.Name}
		for _, liveRule := range liveStatus.Rules {
			if liveRule.Name == desiredRule.Name {
				for _, ancestor := range liveRule.Ancestors {
					if ancestor.ControllerName != patcher.controllerName {
						mergedRule.Ancestors = append(mergedRule.Ancestors, ancestor)
					}
				}
			}
		}
		mergedRule.Ancestors = append(mergedRule.Ancestors, desiredRule.Ancestors...)
		result.Rules = append(result.Rules, mergedRule)
	}
	for _, liveRule := range liveStatus.Rules {
		alreadyIncluded := false
		for _, desiredRule := range result.Rules {
			alreadyIncluded = alreadyIncluded || desiredRule.Name == liveRule.Name
		}
		if alreadyIncluded {
			continue
		}
		// A rule the current spec no longer declares cannot be reported: the status
		// is per declared rule, and the API server keys it by name against a list
		// bounded to sixteen entries. Carrying such a rule forward would keep another
		// controller's entry for a rule that is gone, and a policy renamed rule by
		// rule would eventually exceed that bound -- at which point the whole status,
		// this controller's entries included, is refused.
		if !declaredRuleNames[liveRule.Name] {
			continue
		}
		foreignRule := v3.FrontendPolicyRuleStatus{Name: liveRule.Name}
		for _, ancestor := range liveRule.Ancestors {
			if ancestor.ControllerName != patcher.controllerName {
				foreignRule.Ancestors = append(foreignRule.Ancestors, ancestor)
			}
		}
		if len(foreignRule.Ancestors) > 0 {
			result.Rules = append(result.Rules, foreignRule)
		}
	}
	return result
}
