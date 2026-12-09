// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package frontendpolicy

import (
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

// Test_1: the selected policy's first rule configures the shared frontend, a
// CR-only update reaches the data plane, a model HAProxy refuses leaves the old
// one serving, and a corrected model replaces it.
func (s *FrontendPolicySuite) Test_1_SelectApplyAndCorrectAFrontendModel() {
	const fixtures = "1-select-apply"
	s.applyPolicyFixtures(fixtures, "frontend-primary.yaml", "frontend-alternative.yaml", "policy-selected.yaml", "hugconf-selected.yaml")
	defer func() {
		s.cleanupPolicyFixtures(fixtures, "policy-selected.yaml")
		s.cleanupPolicyFixtures(fixtures, "frontend-primary.yaml", "frontend-alternative.yaml")
	}()
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "selected", expectationPath(fixtures, "policy-selected.yaml"))
	s.expectFrontend(fixtures, "primary")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusOK, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusOK, "")

	// A CR-only event updates the physical frontend and its policy status.
	s.applyPolicyFixtures(fixtures, "frontend-primary-v2.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "selected", expectationPath(fixtures, "policy-programmed.yaml"))
	s.expectFrontend(fixtures, "v2")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusCreated, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusCreated, "")

	// Only HAProxy can reject this fetch: the old worker and the committed
	// frontend continue serving the old model.
	s.applyPolicyFixtures(fixtures, "frontend-primary-invalid.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "selected", expectationPath(fixtures, "policy-application-failed.yaml"))
	s.expectFrontend(fixtures, "v2")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusCreated, "")

	s.applyPolicyFixtures(fixtures, "frontend-primary-corrected.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "selected", expectationPath(fixtures, "policy-programmed.yaml"))
	s.expectFrontend(fixtures, "corrected")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusAccepted, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusAccepted, "")

	// A spec change bumps the policy's metadata.generation; the controller must
	// republish every rule's conditions with the new observedGeneration, not
	// keep the values of the previous generation.
	s.Require().Equal(int64(1), s.policyGeneration("selected"))
	s.applyPolicyFixtures(fixtures, "policy-selected-updated.yaml")
	s.Require().Equal(int64(2), s.policyGeneration("selected"))
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "selected", expectationPath(fixtures, "policy-selected-updated.yaml"))
	s.expectFrontend(fixtures, "corrected")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusAccepted, "")
}

// Test_2: a policy may target a ListenerSet entry; the contribution wins the
// shared port, deleting the ListenerSet hands the port to the next rule, the
// earlier policy is cleared, and removing the selection restores the generated
// routing.
func (s *FrontendPolicySuite) Test_2_SwitchPolicyToAListenerSetAndRemoveSelection() {
	const fixtures = "2-listener-set"
	// Select a first policy, then switch to the replacement: the switch is what
	// clears the policy it displaces.
	s.applyPolicyFixtures(fixtures, "frontend-primary.yaml", "frontend-alternative.yaml", "policy-selected.yaml", "hugconf-selected.yaml")
	s.applyPolicyFixtures(fixtures, "policy-replacement.yaml")
	s.applyClusterFixtures(fixtures, "listenerset-contributed.yaml")
	s.applyPolicyFixtures(fixtures, "hugconf-replacement.yaml")
	defer func() {
		s.cleanupPolicyFixtures(fixtures, "policy-selected.yaml")
		s.cleanupPolicyFixtures(fixtures, "policy-replacement.yaml")
		s.cleanupPolicyFixtures(fixtures, "frontend-primary.yaml", "frontend-alternative.yaml")
	}()

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "replacement", expectationPath(fixtures, "policy-replacement.yaml"))
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "selected", expectationPath(fixtures, "policy-selected-cleared.yaml"))
	s.expectFrontend(fixtures, "alternative")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusNonAuthoritativeInfo, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusNonAuthoritativeInfo, "")

	// Deleting the ListenerSet withdraws its contribution; the second rule,
	// until now conflicted, claims the shared port.
	s.CleanupFixtures(path.Join(utils.GetCRDFixturePath(), fixtures), []string{"listenerset-contributed.yaml"})
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusOK, "")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "replacement", expectationPath(fixtures, "policy-replacement-listenerset-missing.yaml"))
	s.expectFrontend(fixtures, "primary")

	s.applyPolicyFixtures(fixtures, "hugconf-none.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "replacement", expectationPath(fixtures, "policy-replacement-cleared.yaml"))
	s.expectFrontend(fixtures, "cleared")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusNotFound, "")
}

// Test_3: missing targets are reported per rule with their own reason; creating
// the missing Frontend or Gateway resolves the rule, an earlier rule displaces
// the later one on the shared port, and deleting the Gateway reverses both.
func (s *FrontendPolicySuite) Test_3_ReportMissingReferencesAndRecoverWhenTheyAppear() {
	const fixtures = "3-references"
	s.applyPolicyFixtures(fixtures, "frontend-primary-202.yaml", "policy-references.yaml")
	s.applyPolicyFixtures(fixtures, "hugconf-references.yaml")
	defer func() {
		s.cleanupPolicyFixtures(fixtures, "policy-references.yaml")
		s.cleanupPolicyFixtures(fixtures, "frontend-primary-202.yaml", "frontend-late.yaml")
	}()
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "references", expectationPath(fixtures, "policy-references-missing.yaml"))

	// Creating the missing Frontend must be enough: the policy and the Gateways
	// do not change, so this exercises the configuration watch and rebuild path.
	s.applyPolicyFixtures(fixtures, "frontend-late.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "references", expectationPath(fixtures, "policy-references-frontend.yaml"))
	s.expectFrontend(fixtures, "late")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusResetContent, "")

	// A now-resolvable earlier target displaces the later rule on the shared port.
	s.applyClusterFixtures(fixtures, "gateway-late.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "references", expectationPath(fixtures, "policy-references-gateway.yaml"))
	s.expectFrontend(fixtures, "primary-202")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusAccepted, "")

	// Deleting that Gateway takes the same rule back to GatewayNotFound and
	// returns the shared port to the next resolvable rule.
	s.CleanupFixtures(path.Join(utils.GetCRDFixturePath(), fixtures), []string{"gateway-late.yaml"})
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusResetContent, "")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "references", expectationPath(fixtures, "policy-references-frontend.yaml"))
	s.expectFrontend(fixtures, "late")
}

// Test_4: the selected Frontend CR augments the generated frontend instead of
// replacing it; deselecting removes its rule lists and leaves the HTTPRoute
// working.
func (s *FrontendPolicySuite) Test_4_PreserveGeneratedRoutingWhenThePolicyIsRemoved() {
	const fixtures = "4-routing"
	s.applyPolicyFixtures(fixtures, "frontend-routing.yaml", "policy-routing.yaml")
	s.applyClusterFixtures(fixtures, "route-redirect.yaml")
	s.applyPolicyFixtures(fixtures, "hugconf-routing.yaml")
	defer func() {
		s.cleanupPolicyFixtures(fixtures, "policy-routing.yaml")
		s.CleanupFixtures(path.Join(utils.GetCRDFixturePath(), fixtures), []string{"route-redirect.yaml"})
		s.cleanupPolicyFixtures(fixtures, "frontend-routing.yaml")
	}()

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "routing", expectationPath(fixtures, "policy-routing.yaml"))
	s.expectFrontend(fixtures, "routing")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusFound, "routing")

	s.applyPolicyFixtures(fixtures, "hugconf-none.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "routing", expectationPath(fixtures, "policy-routing-cleared.yaml"))
	s.expectFrontend(fixtures, "cleared")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusFound, "")
}

// Test_5: a namespace selector binds every Gateway of that namespace to one
// configuration, and a namespace this instance does not manage is reported on
// the Namespace rather than silently ignored.
func (s *FrontendPolicySuite) Test_5_NamespaceSelectorBindsEveryGatewayOfTheNamespace() {
	const fixtures = "5-namespace-selector"
	s.applyPolicyFixtures(fixtures, "frontend-zone.yaml", "policy-zone.yaml", "hugconf-zone.yaml")
	defer func() {
		s.cleanupPolicyFixtures(fixtures, "policy-zone.yaml", "policy-empty.yaml")
		s.cleanupPolicyFixtures(fixtures, "frontend-zone.yaml")
	}()
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "zone-policy", expectationPath(fixtures, "policy-zone.yaml"))
	s.expectFrontend(fixtures, "zone")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusNoContent, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusNoContent, "")

	s.applyPolicyFixtures(fixtures, "policy-empty.yaml", "hugconf-empty.yaml")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "empty-policy", expectationPath(fixtures, "policy-empty.yaml"))
}

// Test_05: a listener the aggregation refused (a ListenerSet entry whose
// hostname the Gateway's own listener already claimed) cannot carry the
// Frontend CR its rule selects; the served listener's configuration applies.
func (s *FrontendPolicySuite) Test_05_RefusedListenerNeverCarriesItsFrontendCR() {
	const fixtures = "05-refused-listener"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.applyPolicyFixtures(fixtures, "frontend-refused.yaml", "frontend-served.yaml", "policy-refused.yaml")
	s.applyClusterFixtures(fixtures, "listenerset-conflict.yaml")
	s.applyPolicyFixtures(fixtures, "hugconf-refused.yaml")
	defer func() {
		s.CleanupFixturesInNamespace(fixturePath, policyNamespace, []string{"policy-refused.yaml"})
		s.CleanupFixtures(fixturePath, []string{"listenerset-conflict.yaml"})
		s.CleanupFixturesInNamespace(fixturePath, policyNamespace, []string{"frontend-refused.yaml", "frontend-served.yaml"})
	}()

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "refused-listener", expectationPath(fixtures, "policy-refused.yaml"))
	s.expectFrontend(fixtures, "served")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusPartialContent, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusPartialContent, "")
}

// Test_6: a target without a sectionName designates every listener of that
// resource, and a second target selecting the same Frontend CR shares the
// configuration instead of competing for it.
func (s *FrontendPolicySuite) Test_6_WholeResourceTargetsShareOneConfiguration() {
	const fixtures = "6-whole-resource"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.applyPolicyFixtures(fixtures, "frontend-shared.yaml", "policy-shared.yaml", "hugconf-shared.yaml")
	defer s.CleanupFixturesInNamespace(fixturePath, policyNamespace, []string{"policy-shared.yaml", "frontend-shared.yaml"})

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "shared", expectationPath(fixtures, "policy-shared.yaml"))
	s.expectFrontend(fixtures, "shared")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusPartialContent, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusPartialContent, "")
}

// Test_7: a rule whose Frontend CR cannot carry the listener is refused with
// IncompatibleConfiguration and does not reserve the shared port; the next
// rule configures it.
func (s *FrontendPolicySuite) Test_7_IncompatibleRuleDoesNotReserveTheFrontend() {
	const fixtures = "7-incompatible"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.applyPolicyFixtures(fixtures, "frontend-incompatible.yaml", "frontend-good.yaml", "policy-incompatible.yaml", "hugconf-incompatible.yaml")
	defer s.CleanupFixturesInNamespace(fixturePath, policyNamespace, []string{"policy-incompatible.yaml", "frontend-incompatible.yaml", "frontend-good.yaml"})

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "incompatible", expectationPath(fixtures, "policy-incompatible.yaml"))
	s.expectFrontend(fixtures, "good")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusMultiStatus, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusMultiStatus, "")
}

// Test_8: an earlier namespace rule claims the shared port before a later
// explicit target is examined, so the explicit rule is the one conflicted.
func (s *FrontendPolicySuite) Test_8_EarlierNamespaceRuleOutranksALaterExplicitTarget() {
	const fixtures = "8-namespace-precedence"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.applyPolicyFixtures(fixtures, "frontend-zone.yaml", "frontend-explicit.yaml", "policy-precedence.yaml", "hugconf-precedence.yaml")
	defer s.CleanupFixturesInNamespace(fixturePath, policyNamespace, []string{"policy-precedence.yaml", "frontend-zone.yaml", "frontend-explicit.yaml"})

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "precedence", expectationPath(fixtures, "policy-precedence.yaml"))
	s.expectFrontend(fixtures, "zone")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusAlreadyReported, "")
	s.expectPolicyResponse("b.frontend-policy.example", http.StatusAlreadyReported, "")
}

// Test_9: deleting the selected policy leaves no attachment behind; the
// frontend returns to the model the generated configuration alone produces.
func (s *FrontendPolicySuite) Test_9_PolicyDeletedWhileSelectedLeavesNoStaleAttachment() {
	const fixtures = "9-deleted-policy"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.applyPolicyFixtures(fixtures, "frontend-deleted.yaml", "policy-deleted.yaml", "hugconf-deleted.yaml")
	defer s.CleanupFixturesInNamespace(fixturePath, policyNamespace,
		[]string{"frontend-deleted.yaml", "hugconf-deleted.yaml"})

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "deleted", expectationPath(fixtures, "policy-deleted.yaml"))
	s.expectFrontend(fixtures, "deleted")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusAccepted, "")

	// The HugConf keeps naming the policy; deleting it must withdraw the
	// configuration instead of leaving the last applied model on the frontend.
	s.CleanupFixturesInNamespace(fixturePath, policyNamespace, []string{"policy-deleted.yaml"})
	// The request proves the withdrawal before the model is compared.
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusNotFound, "")
	s.expectFrontend(fixtures, "cleared")
}

// Test_10: deleting the Frontend CR a selected rule names reports the target
// as missing and withdraws what the rule contributed. The policy and the
// HugConf stay untouched: this is the Frontend-side counterpart of Test_9.
func (s *FrontendPolicySuite) Test_10_FrontendDeletedWhileSelectedLeavesNoStaleAttachment() {
	const fixtures = "10-frontend-deleted"
	fixturePath := path.Join(utils.GetCRDFixturePath(), fixtures)
	s.applyPolicyFixtures(fixtures, "frontend-deleted.yaml", "policy-deleted.yaml", "hugconf-deleted.yaml")
	defer s.CleanupFixturesInNamespace(fixturePath, policyNamespace,
		[]string{"policy-deleted.yaml", "hugconf-deleted.yaml"})

	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "deleted", expectationPath(fixtures, "policy-deleted.yaml"))
	s.expectFrontend(fixtures, "applied")
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusAccepted, "")

	// Only the Frontend CR goes away: the policy still names it and the HugConf
	// still selects the policy, so the rule must report the missing object.
	s.cleanupPolicyFixtures(fixtures, "frontend-deleted.yaml")
	// The request proves the withdrawal before the model is compared.
	s.expectPolicyResponse("a.frontend-policy.example", http.StatusNotFound, "")
	s.ExpectFrontendPolicyStatus(s.IntTest().Ctx, policyNamespace, "deleted", expectationPath(fixtures, "policy-frontend-missing.yaml"))
	s.expectFrontend(fixtures, "cleared")
}

func (s *FrontendPolicySuite) policyGeneration(name string) int64 {
	policy := &v3.FrontendPolicy{}
	s.Require().NoError(s.IntTest().Client.Get(
		s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: name}, policy))
	return policy.Generation
}

// expectFrontend compares the full frontend model the policy selects with the
// YAML expectation of one state. With HUG_DUMP_FRONTENDS set, the state is
// captured from the run instead, so a new expectation is read off the actual
// object rather than rebuilt by hand.
func (s *FrontendPolicySuite) expectFrontend(fixtures, state string) {
	expectation := path.Join(utils.GetCRDFixturePath(), fixtures, "expectations", "frontends", state)
	if root := os.Getenv("HUG_DUMP_FRONTENDS"); root != "" {
		s.dumpFrontend(path.Join(root, fixtures, state))
		return
	}
	s.ExpectFrontends(s.IntTest().Ctx, expectation, []string{"hug_http_31081"})
}

// dumpFrontend writes the running frontend of the suite's port as an
// expectation, with the run's ports translated back to the template numbers.
func (s *FrontendPolicySuite) dumpFrontend(exportDir string) {
	frontends, err := s.IntTest().HaproxyClient.FrontendsGet()
	s.Require().NoError(err)
	wanted := "hug_http_" + strconv.Itoa(s.IntTest().PortMap[templatedHTTPPort])
	for _, frontend := range frontends {
		if frontend.Name != wanted {
			continue
		}
		data, err := yaml.Marshal(frontend)
		s.Require().NoError(err)
		content := string(data)
		for template, mapped := range s.IntTest().PortMap {
			content = strings.ReplaceAll(content, strconv.Itoa(mapped), strconv.Itoa(template))
		}
		s.Require().NoError(os.MkdirAll(exportDir, 0o755))
		s.Require().NoError(os.WriteFile(path.Join(exportDir, "hug_http_31081.yaml"), []byte(content), 0o644))
	}
}
