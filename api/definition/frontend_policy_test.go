// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package definition

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsconversion "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	celvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

func frontendPolicyValidationSchema(t *testing.T) *apiextensions.JSONSchemaProps {
	t.Helper()
	return frontendResourceValidationSchema(t, frontendPolicies)
}

func frontendResourceValidationSchema(t *testing.T, manifest []byte) *apiextensions.JSONSchemaProps {
	t.Helper()
	var definition apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal(manifest, &definition))
	apiextensionsv1.SetDefaults_CustomResourceDefinition(&definition)
	definition.Status.StoredVersions = []string{"v3"}
	var internalDefinition apiextensions.CustomResourceDefinition
	require.NoError(t, apiextensionsconversion.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&definition, &internalDefinition, nil))
	require.Empty(t, crdvalidation.ValidateCustomResourceDefinition(context.Background(), &internalDefinition), "the generated CRD and CEL cost estimates must pass API-server admission")
	if internalDefinition.Spec.Validation != nil {
		return internalDefinition.Spec.Validation.OpenAPIV3Schema
	}
	return internalDefinition.Spec.Versions[0].Schema.OpenAPIV3Schema
}

func TestFrontendPolicyExampleMatchesGeneratedSchemas(t *testing.T) {
	manifest, err := os.ReadFile("../../example/customresource/frontend-policy/resources.yaml")
	require.NoError(t, err)
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	validated := 0
	for {
		var object map[string]any
		decodeError := decoder.Decode(&object)
		if decodeError == io.EOF {
			break
		}
		require.NoError(t, decodeError)
		var schemaBytes []byte
		switch object["kind"] {
		case "Frontend":
			schemaBytes = frontends
		case "FrontendPolicy":
			schemaBytes = frontendPolicies
		default:
			continue
		}
		openAPISchema := frontendResourceValidationSchema(t, schemaBytes)
		openAPIValidator, _, err := validation.NewSchemaValidator(openAPISchema)
		require.NoError(t, err)
		require.Empty(t, validation.ValidateCustomResource(field.NewPath("example"), object, openAPIValidator))
		structural, err := schema.NewStructural(openAPISchema)
		require.NoError(t, err)
		if validator := celvalidation.NewValidator(structural, true, celconfig.PerCallLimit); validator != nil {
			validationErrors, _ := validator.Validate(context.Background(), field.NewPath("example"), structural, object, nil, celconfig.RuntimeCELCostBudget)
			require.Empty(t, validationErrors)
		}
		validated++
	}
	require.Equal(t, 3, validated, "two Frontend configurations and their policy must be schema-validated")
}

// schemaMap returns the nested map at the given path, failing the test instead of
// panicking when the published schema does not have the expected shape.
func schemaMap(t *testing.T, root map[string]any, path ...string) map[string]any {
	t.Helper()
	current := root
	for _, key := range path {
		child, ok := current[key].(map[string]any)
		require.Truef(t, ok, "schema field %q is not a map", key)
		current = child
	}
	return current
}

// TestFrontendPolicyNamespaceListRejectsDuplicates pins the schema constraint the
// API server enforces but the offline schema validator does not: a set list
// refuses two identical entries when the object is submitted.
func TestFrontendPolicyNamespaceListRejectsDuplicates(t *testing.T) {
	var definition map[string]any
	require.NoError(t, yaml.Unmarshal(frontendPolicies, &definition))

	versions, ok := schemaMap(t, definition, "spec")["versions"].([]any)
	require.True(t, ok && len(versions) > 0, "the published CRD declares no version")
	version, ok := versions[0].(map[string]any)
	require.True(t, ok, "the first served version is not a map")

	rule := schemaMap(t, version, "schema", "openAPIV3Schema", "properties", "spec", "properties", "rules")
	namespaces := schemaMap(t, rule, "items", "properties", "targetNamespaces")

	require.Equal(t, "set", namespaces["x-kubernetes-list-type"],
		"targetNamespaces must stay a set: the API server rejects duplicates on submission, and CEL cannot see metadata.namespace to deduplicate them")
}

func TestFrontendPolicyAdmissionRejectsExplicitOverlaps(t *testing.T) {
	policySchema := frontendPolicyValidationSchema(t)
	structural, err := schema.NewStructural(policySchema)
	require.NoError(t, err)
	celValidator := celvalidation.NewValidator(structural, true, celconfig.PerCallLimit)
	openAPIValidator, _, err := validation.NewSchemaValidator(policySchema)
	require.NoError(t, err)

	target := func(listenerName string) map[string]any {
		reference := map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "namespace": "apps", "name": "gateway"}
		if listenerName != "" {
			reference["sectionName"] = listenerName
		}
		return reference
	}
	rule := func(name string, targets ...any) map[string]any {
		return map[string]any{"name": name, "targetRefs": targets, "frontendRef": map[string]any{"name": "tuning"}}
	}
	cases := []struct {
		name  string
		rules []any
		valid bool
	}{
		{"different sections", []any{rule("http", target("http")), rule("https", target("https"))}, true},
		{"duplicate rule names", []any{rule("same", target("http")), rule("same", target("https"))}, false},
		{"duplicate within rule", []any{rule("http", target("http"), target("http"))}, false},
		{"duplicate across rules", []any{rule("first", target("http")), rule("second", target("http"))}, false},
		{"whole resource overlaps section", []any{rule("whole", target("")), rule("part", target("http"))}, false},
		{"whole resource alone", []any{rule("whole", target(""))}, true},
	}
	var maximumRules []any
	for ruleIndex := range 16 {
		var targets []any
		for targetIndex := range 8 {
			reference := target("http")
			reference["name"] = strings.Repeat("a", 240) + fmt.Sprintf("-%02d-%02d", ruleIndex, targetIndex)
			targets = append(targets, reference)
		}
		maximumRules = append(maximumRules, rule(fmt.Sprintf("rule-%02d", ruleIndex), targets...))
	}
	cases = append(cases, struct {
		name  string
		rules []any
		valid bool
	}{"maximum cardinality and long names", maximumRules, true})
	var maximumSections []any
	for ruleIndex := range 16 {
		var targets []any
		for targetIndex := range 8 {
			reference := target(strings.Repeat("s", 240) + fmt.Sprintf("-%02d-%02d", ruleIndex, targetIndex))
			reference["name"] = strings.Repeat("g", 253)
			targets = append(targets, reference)
		}
		maximumSections = append(maximumSections, rule(fmt.Sprintf("rule-%02d", ruleIndex), targets...))
	}
	cases = append(cases, struct {
		name  string
		rules []any
		valid bool
	}{"maximum sections on same long target", maximumSections, true})
	namespaceRule := func(name string, namespaces ...any) map[string]any {
		return map[string]any{"name": name, "targetNamespaces": namespaces, "frontendRef": map[string]any{"name": "tuning"}}
	}
	cases = append(cases,
		struct {
			name  string
			rules []any
			valid bool
		}{"namespace selector without targetRefs", []any{namespaceRule("team-a", "apps")}, true},
		struct {
			name  string
			rules []any
			valid bool
		}{"namespace selector combined with a named target", []any{
			map[string]any{"name": "mixed", "targetNamespaces": []any{"apps"}, "targetRefs": []any{target("http")}, "frontendRef": map[string]any{"name": "tuning"}},
		}, true},
		struct {
			name  string
			rules []any
			valid bool
		}{"rule with no target at all", []any{map[string]any{"name": "empty", "frontendRef": map[string]any{"name": "tuning"}}}, false},
		struct {
			name  string
			rules []any
			valid bool
		}{"explicitly empty target lists", []any{map[string]any{"name": "empty-lists", "targetRefs": []any{}, "targetNamespaces": []any{}, "frontendRef": map[string]any{"name": "tuning"}}}, false},
	)

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			policy := map[string]any{
				"apiVersion": "gate.v3.haproxy.org/v3", "kind": "FrontendPolicy",
				"metadata": map[string]any{"name": "tuning"}, "spec": map[string]any{"rules": testCase.rules},
			}
			validationErrors := validation.ValidateCustomResource(field.NewPath("policy"), policy, openAPIValidator)
			celErrors, _ := celValidator.Validate(context.Background(), field.NewPath("policy"), structural, policy, nil, celconfig.RuntimeCELCostBudget)
			validationErrors = append(validationErrors, celErrors...)
			if testCase.valid {
				require.Empty(t, validationErrors)
			} else {
				require.NotEmpty(t, validationErrors)
			}
		})
	}
}
