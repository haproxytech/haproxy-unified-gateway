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

package haproxy

import (
	"fmt"

	"github.com/go-openapi/strfmt"
	"github.com/haproxytech/client-native/v6/models"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/imdario/mergo"
)

// mergeSelectedFrontendCR composes exactly one CR with the controller's frontend.
// Routing rules are retained and the CR's rules appended. The listening sockets,
// frontend identity, mode and provenance always come from the generated model.
// Neither the stored CR nor the caller's generated model is mutated on failure.
func mergeSelectedFrontendCR(generatedFrontend *models.Frontend, frontendCR *v3.Frontend) (*models.Frontend, error) {
	contribution := frontendCR.DeepCopy().Spec.Frontend
	if contribution.Mode != "" && contribution.Mode != generatedFrontend.Mode {
		return nil, fmt.Errorf("frontend %s/%s requests mode %q, listener requires %q",
			frontendCR.Namespace, frontendCR.Name, contribution.Mode, generatedFrontend.Mode)
	}
	contribution.Name, contribution.Mode = "", ""
	contribution.Binds, contribution.Metadata = nil, nil
	mergedFrontend, err := DeepCopyFrontend(generatedFrontend)
	if err != nil {
		return nil, err
	}
	if err := mergo.Merge(mergedFrontend, &contribution, mergo.WithOverride, mergo.WithAppendSlice); err != nil {
		return nil, err
	}
	if err := mergedFrontend.Validate(strfmt.Default); err != nil {
		return nil, fmt.Errorf("frontend %s/%s cannot be applied: %w", frontendCR.Namespace, frontendCR.Name, err)
	}
	return mergedFrontend, nil
}
