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
package diffs

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

func makeMetadata(gatewayEntries map[string]any) map[string]any {
	return makeMetadataKinds(map[string]map[string]any{"Gateway": gatewayEntries})
}

func makeMetadataKinds(kinds map[string]map[string]any) map[string]any {
	return map[string]any{
		metadata.UnifiedGatewayMetaDataKey: kinds,
	}
}

func gatewayEntry(generation float64, linkID string) map[string]any {
	return map[string]any{
		"Generation": generation,
		"LinkID":     linkID,
	}
}

func TestExtractGatewayGenerationsFromFrontend(t *testing.T) {
	tests := []struct {
		name     string
		frontend *models.Frontend
		want     map[types.NamespacedName]int64
	}{
		{
			name:     "nil frontend",
			frontend: nil,
			want:     map[types.NamespacedName]int64{},
		},
		{
			name:     "nil metadata",
			frontend: &models.Frontend{},
			want:     map[types.NamespacedName]int64{},
		},
		{
			name: "metadata missing hug key",
			frontend: &models.Frontend{
				Metadata: map[string]any{"other": "value"},
			},
			want: map[types.NamespacedName]int64{},
		},
		{
			name: "hug key present but no Gateway section",
			frontend: &models.Frontend{
				Metadata: map[string]any{
					metadata.UnifiedGatewayMetaDataKey: map[string]any{
						"SomethingElse": map[string]any{},
					},
				},
			},
			want: map[types.NamespacedName]int64{},
		},
		{
			name: "single gateway",
			frontend: &models.Frontend{
				Metadata: makeMetadata(map[string]any{
					"default/my-gw": gatewayEntry(7, "link-1"),
				}),
			},
			want: map[types.NamespacedName]int64{
				{Namespace: "default", Name: "my-gw"}: 7,
			},
		},
		{
			name: "multiple gateways",
			frontend: &models.Frontend{
				Metadata: makeMetadata(map[string]any{
					"default/gw-a": gatewayEntry(3, "link-1"),
					"infra/gw-b":   gatewayEntry(10, "link-2"),
					"staging/gw-c": gatewayEntry(1, "link-3"),
				}),
			},
			want: map[types.NamespacedName]int64{
				{Namespace: "default", Name: "gw-a"}: 3,
				{Namespace: "infra", Name: "gw-b"}:   10,
				{Namespace: "staging", Name: "gw-c"}: 1,
			},
		},
		{
			name: "entry with invalid namespace/name (no slash) is skipped",
			frontend: &models.Frontend{
				Metadata: makeMetadata(map[string]any{
					"no-slash":      gatewayEntry(5, "link-1"),
					"default/valid": gatewayEntry(2, "link-2"),
				}),
			},
			want: map[types.NamespacedName]int64{
				{Namespace: "default", Name: "valid"}: 2,
			},
		},
		{
			name: "entry missing Generation field is skipped",
			frontend: &models.Frontend{
				Metadata: makeMetadata(map[string]any{
					"default/no-gen": map[string]any{"LinkID": "link-1"},
					"default/valid":  gatewayEntry(4, "link-2"),
				}),
			},
			want: map[types.NamespacedName]int64{
				{Namespace: "default", Name: "valid"}: 4,
			},
		},
		{
			name: "Generation field is not a number is skipped",
			frontend: &models.Frontend{
				Metadata: makeMetadata(map[string]any{
					"default/bad-gen": map[string]any{"Generation": "not-a-number"},
					"default/valid":   gatewayEntry(9, "link-1"),
				}),
			},
			want: map[types.NamespacedName]int64{
				{Namespace: "default", Name: "valid"}: 9,
			},
		},
		{
			name: "generation zero is preserved",
			frontend: &models.Frontend{
				Metadata: makeMetadata(map[string]any{
					"default/gw": gatewayEntry(0, "link-1"),
				}),
			},
			want: map[types.NamespacedName]int64{
				{Namespace: "default", Name: "gw"}: 0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := make(tree.ObservedGenerationsByOwner)
			extractObservedGenerationsFromFrontend(tt.frontend, all)
			// Every fixture above is Gateway-declared; the kinds are covered apart.
			got := make(map[types.NamespacedName]int64)
			for owner, gen := range all {
				if owner.Kind == tree.OwnerKindGateway {
					got[owner.Key] = gen
				}
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d entries, want %d: got=%v want=%v", len(got), len(tt.want), got, tt.want)
			}
			for k, wantGen := range tt.want {
				gotGen, ok := got[k]
				if !ok {
					t.Errorf("missing key %v in result", k)
					continue
				}
				if gotGen != wantGen {
					t.Errorf("key %v: got generation %d, want %d", k, gotGen, wantGen)
				}
			}
		})
	}
}

// A frontend records the generation of every resource its listeners answer to, under the
// kind of the resource that declares them: the Gateway for its own listeners, the
// ListenerSet for an entry it contributed. The two can share a name, so the kind is what
// keeps their generations apart.
func TestExtractObservedGenerationsKeepsEachDeclaringKind(t *testing.T) {
	frontend := &models.Frontend{
		Metadata: makeMetadataKinds(map[string]map[string]any{
			"Gateway":     {"infra/shared": gatewayEntry(3, "link-1")},
			"ListenerSet": {"infra/shared": gatewayEntry(11, "link-1")},
		}),
	}

	got := make(tree.ObservedGenerationsByOwner)
	extractObservedGenerationsFromFrontend(frontend, got)

	want := tree.ObservedGenerationsByOwner{
		{Kind: tree.OwnerKindGateway, Key: types.NamespacedName{Namespace: "infra", Name: "shared"}}:     3,
		{Kind: tree.OwnerKindListenerSet, Key: types.NamespacedName{Namespace: "infra", Name: "shared"}}: 11,
	}

	if len(got) != len(want) {
		t.Fatalf("got %d owners, want %d: got=%v want=%v", len(got), len(want), got, want)
	}
	for owner, wantGen := range want {
		gotGen, ok := got[owner]
		if !ok {
			t.Errorf("missing owner %v in result", owner)
			continue
		}
		if gotGen != wantGen {
			t.Errorf("owner %v: got generation %d, want %d", owner, gotGen, wantGen)
		}
	}
}

// A set that changes only a map file must still be sent: maps are no longer
// written as a side effect of computing the configuration.
func TestMapOnlyDiffSetIsNotEmpty(t *testing.T) {
	d := HaproxyConfDiffs{
		Created: structured.NewStructuredConf(),
		Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps: map[MapKey]MapFileDiff{
			{Frontend: "fe", File: "test.map"}: {Entries: []MapEntryDiff{
				{Key: "a.example/", Op: MapCreate, Value: "be"},
			}},
		},
	}
	if d.IsConfigEmpty() {
		t.Fatal("a map-only diff set was reported empty and would never be sent")
	}
}

// The channel is the only interface between Gate and an external applier:
// everything HUG used to apply itself must travel in the set.
func TestDiffPayloadCarriesEveryItem(t *testing.T) {
	d := HaproxyConfDiffs{
		Created: structured.NewStructuredConf(),
		Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps: map[MapKey]MapFileDiff{
			{Frontend: "fe", File: "path_exact.map"}: {Entries: []MapEntryDiff{
				{Key: "a.example/", Op: MapUpdate, Value: "be"},
			}},
		},
	}
	d.Created.Certs["cert.pem"] = certificate.NewCertificateData(
		fileutils.FilePath{Dir: "/certs", FileName: "cert.pem"}, []byte("pem"))
	d.Created.CrtLists["list"] = certificate.NewCrtListData(
		fileutils.FilePath{Dir: "/certs", FileName: "list"}, []string{"/certs/cert.pem"})
	server := models.Server{Name: "srv", Address: "10.0.0.1"}
	d.Updated.Backends["be"] = &models.Backend{Name: "be", Servers: map[string]models.Server{"srv": server}}

	if d.IsConfigEmpty() {
		t.Fatal("a set carrying maps, certificates, crt-lists and servers was reported empty")
	}
	if len(d.Maps) != 1 || len(d.Created.Certs) != 1 || len(d.Created.CrtLists) != 1 {
		t.Fatal("an item does not travel in the payload")
	}
	if got := d.Updated.Backends["be"].Servers["srv"]; got.Address != server.Address {
		t.Fatalf("the desired server set does not travel in the backend section: %+v", got)
	}
}

func mapFingerprintSet(frontend, file, key string, op MapOperation, value string) HaproxyConfDiffs {
	return HaproxyConfDiffs{
		Created: structured.NewStructuredConf(),
		Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
		Maps: map[MapKey]MapFileDiff{
			{Frontend: frontend, File: file}: {Entries: []MapEntryDiff{
				{Key: key, Op: op, Value: value},
			}},
		},
	}
}

// The fingerprint identifies the map input a retry would resend. It hashes the
// entries, never a rendered file: there is no file to render from the payload.
func TestMapPayloadFingerprint(t *testing.T) {
	base := mapFingerprintSet("fe", "path_exact.map", "a.example/", MapCreate, "be1")
	if again := mapFingerprintSet("fe", "path_exact.map", "a.example/", MapCreate, "be1"); base.ResourceFingerprint() != again.ResourceFingerprint() {
		t.Fatal("the same map payload produced two different fingerprints")
	}

	changed := map[string]HaproxyConfDiffs{
		"value":     mapFingerprintSet("fe", "path_exact.map", "a.example/", MapCreate, "be2"),
		"operation": mapFingerprintSet("fe", "path_exact.map", "a.example/", MapDelete, "be1"),
		"key":       mapFingerprintSet("fe", "path_exact.map", "b.example/", MapCreate, "be1"),
		"file":      mapFingerprintSet("fe", "path_prefix.map", "a.example/", MapCreate, "be1"),
		"frontend":  mapFingerprintSet("other", "path_exact.map", "a.example/", MapCreate, "be1"),
	}
	baseFingerprint := base.ResourceFingerprint()
	for name, set := range changed {
		if set.ResourceFingerprint() == baseFingerprint {
			t.Errorf("a changed map %s did not change the fingerprint", name)
		}
	}
}

func TestObservedUIDsByOwnerFromFrontend(t *testing.T) {
	frontend := &models.Frontend{
		Metadata: makeMetadataKinds(map[string]map[string]any{
			"Gateway":     {"infra/gw": map[string]any{"Generation": float64(1), "LinkID": "id", "UID": "gw-uid"}},
			"ListenerSet": {"tenant/ls": map[string]any{"Generation": float64(2), "LinkID": "id", "UID": "ls-uid"}},
		}),
	}
	diffs := HaproxyConfDiffs{
		Created: structured.Structured{Frontends: map[string]*models.Frontend{"fe": frontend}},
	}

	got := diffs.ObservedUIDsByOwner()

	require.Equal(t, map[ObservedOwner]types.UID{
		{Kind: "Gateway", Key: types.NamespacedName{Namespace: "infra", Name: "gw"}}:      "gw-uid",
		{Kind: "ListenerSet", Key: types.NamespacedName{Namespace: "tenant", Name: "ls"}}: "ls-uid",
	}, got)
}
