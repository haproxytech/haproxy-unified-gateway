// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package utils

import "testing"

func TestManifestDeclaresAnyKind(t *testing.T) {
	tests := []struct {
		name          string
		dir           string
		manifestNames []string
		kinds         []string
		want          bool
	}{
		{
			name:  "httproute",
			dir:   "../httproute/manifests/basic/ok",
			kinds: []string{"HTTPRoute", "Ingress"},
			want:  true,
		},
		{
			name:  "ingress",
			dir:   "../ingress/manifests/basic/pathtype",
			kinds: []string{"HTTPRoute", "Ingress"},
			want:  true,
		},
		{
			name:  "tlsroute",
			dir:   "../tlsroute/manifests/sslpassthrough",
			kinds: []string{"HTTPRoute", "Ingress", "TLSRoute"},
			want:  true,
		},
		{
			name:  "tlsroute not in the kinds asked for",
			dir:   "../tlsroute/manifests/sslpassthrough",
			kinds: []string{"HTTPRoute", "Ingress"},
			want:  false,
		},
		{
			name:  "no routing kind",
			dir:   "../gatewayclass/manifests/validRef",
			kinds: []string{"HTTPRoute", "Ingress"},
			want:  false,
		},
		{
			name:          "filtered out",
			dir:           "../httproute/manifests/basic/ok",
			manifestNames: []string{"gateway.yaml"},
			kinds:         []string{"HTTPRoute", "Ingress"},
			want:          false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ManifestDeclaresAnyKind(tt.dir, tt.manifestNames, tt.kinds...)
			if err != nil {
				t.Fatalf("ManifestDeclaresAnyKind: %v", err)
			}
			if got != tt.want {
				t.Fatalf("ManifestDeclaresAnyKind: got %v, want %v", got, tt.want)
			}
		})
	}
}
