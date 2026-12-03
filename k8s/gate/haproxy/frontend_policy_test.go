// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package haproxy

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/stretchr/testify/require"
)

func TestSelectedFrontendCRKeepsGeneratedIdentityAndRouting(t *testing.T) {
	generated := &models.Frontend{
		Name: "hug_http_8080", Mode: "http", DefaultBackend: "fallback",
		Binds:               map[string]models.Bind{"v4": {Name: "v4", Address: "0.0.0.0", Port: new(int64(8080))}},
		Metadata:            map[string]any{"hug": map[string]any{"controller": "test"}},
		HTTPRequestRuleList: []*models.HTTPRequestRule{{Type: "deny", DenyStatus: new(int64(404))}},
	}
	frontendCR := &v3.Frontend{
		Namespace: "platform", Name: "tuning",
		Spec: v3.FrontendSpec{Frontend: models.Frontend{
			Name: "not-the-generated-name", DefaultBackend: "custom-fallback",
			Binds:               map[string]models.Bind{"other": {Name: "other", Port: new(int64(9999))}},
			Metadata:            map[string]any{"replaces": "nothing"},
			HTTPRequestRuleList: []*models.HTTPRequestRule{{Type: "deny", DenyStatus: new(int64(403))}},
		}},
	}
	merged, err := mergeSelectedFrontendCR(generated, frontendCR)
	require.NoError(t, err)
	require.Equal(t, generated.Name, merged.Name)
	require.Equal(t, generated.Mode, merged.Mode)
	require.Equal(t, generated.Binds, merged.Binds)
	require.Equal(t, generated.Metadata, merged.Metadata)
	require.Equal(t, "custom-fallback", merged.DefaultBackend)
	require.Len(t, merged.HTTPRequestRuleList, 2)
	require.Equal(t, int64(404), *merged.HTTPRequestRuleList[0].DenyStatus)
	require.Equal(t, int64(403), *merged.HTTPRequestRuleList[1].DenyStatus)
	require.Len(t, generated.HTTPRequestRuleList, 1, "the generated model must not be mutated")
	require.Equal(t, "not-the-generated-name", frontendCR.Spec.Name, "the CR in the store must not be mutated")
	require.Contains(t, frontendCR.Spec.Binds, "other")
}

func TestSelectedFrontendCRRejectsIncompatibleModeWithoutMutatingTheModel(t *testing.T) {
	generated := &models.Frontend{Name: "hug_http_8080", Mode: "http"}
	frontendCR := &v3.Frontend{
		Namespace: "platform", Name: "wrong-mode",
		Spec: v3.FrontendSpec{Frontend: models.Frontend{Mode: "tcp"}},
	}
	merged, err := mergeSelectedFrontendCR(generated, frontendCR)
	require.ErrorContains(t, err, "listener requires")
	require.Nil(t, merged)
	require.Equal(t, "http", generated.Mode)
}
