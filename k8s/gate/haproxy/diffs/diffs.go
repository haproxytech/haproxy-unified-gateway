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

// Package diffs defines the Gate/applier contract: the payload Gate computes
// for one apply attempt (HaproxyConfDiffs) and the result the applier sends
// back (HaproxyConfResult). The payload carries value data only, never
// filesystem paths, runtime commands or Gate tree state, so an embedder such
// as an applier can apply it in another process.
package diffs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

type MergeStrategies struct {
	Global   string // override or append
	Defaults string // override or append
}

// ObservedGenerationsByOwner maps each owner a frontend was programmed from to the
// highest generation it was programmed from, so the owner is part of the key.
// It is declared in observed.go as part of the diff contract.
// HaproxyConfResult is the outcome of a single HaproxyConfDiffs processing
// cycle, sent to the controller on the apply result channel. It exists to patch
// Kubernetes status: no diff computation reads it.
type HaproxyConfResult struct {
	// Err is the attempt outcome: nil means the configuration was applied.
	Err error
	// ObservedGenerationsByOwner is the declaring resource -> generation the
	// attempt carried, so status can skip a spec that moved since.
	ObservedGenerationsByOwner ObservedGenerationsByOwner
	// ObservedUIDsByOwner is the declaring resource -> UID the attempt carried,
	// so a result from a deleted and recreated resource is not applied to its
	// replacement.
	ObservedUIDsByOwner map[ObservedOwner]types.UID
	// FrontendPolicyGenerations is the policy generation each policy
	// configuration decision was taken at, echoed for status staleness checks.
	FrontendPolicyGenerations map[types.NamespacedName]int64
	// VirtualListenerNamesWithFrontendPolicy names the VirtualListeners whose
	// outcome this attempt decided, and the generations of the policies that
	// selected them. A reload-only retry carries every policy-configured
	// VirtualListener, because the reload re-checks the whole configuration.
	VirtualListenerNamesWithFrontendPolicy []string
	// AttemptID identifies the attempt in logs only.
	AttemptID uint64
}

// MapKey identifies one map file independently of any applier's layout.
type MapKey struct {
	// Frontend is the logical owner: the HAProxy frontend name.
	Frontend string
	// File is the map file's base name ("path_exact.map"), never a local path.
	File string
}

// MapFileDiff carries the entry changes of one map file. Entries is empty when
// the file is delivered only as the empty placeholder the configuration
// references.
type MapFileDiff struct {
	Entries []MapEntryDiff
}

// MapEntryDiff is one real per-key change. Value is the rendered map value and
// is empty for a delete.
type MapEntryDiff struct {
	Key   string
	Op    MapOperation
	Value string
}

// MapOperation is advisory to embedders whose storage distinguishes creates
// from updates. HUG's disk and runtime paths treat create and update as an
// upsert.
type MapOperation string

const (
	MapCreate MapOperation = "create"
	MapUpdate MapOperation = "update"
	MapDelete MapOperation = "delete"
)

// HaproxyConfDiffs is the desired HAProxy configuration diff Gate sends to the
// applier for one attempt. It carries only changes against Gate's own
// last-computed desired state.
type HaproxyConfDiffs struct {
	// Created holds the structured sections (frontends, backends, global,
	// defaults, certs, crt-lists) to create.
	Created structured.Structured
	// Updated holds the structured sections to update.
	Updated structured.Structured
	// Deleted holds the structured sections to delete.
	Deleted structured.Structured
	// FrontendPolicyGenerations is the policy generation each policy
	// configuration decision of this set was taken at.
	FrontendPolicyGenerations map[types.NamespacedName]int64
	// Maps carries the changed entries of each delivered map file. It never
	// carries the full map content: an ordinary update is proportional to what
	// changed.
	Maps map[MapKey]MapFileDiff
	// MergeStrategies tells the applier how to merge each section kind
	// ("override" or "append").
	MergeStrategies MergeStrategies
	// VirtualListenerNamesWithFrontendPolicy names the VirtualListeners whose
	// outcome this set decides, echoed in the result of the attempt that
	// carries it.
	VirtualListenerNamesWithFrontendPolicy []string
	// ReloadNeed asks the applier for a reload even when the configuration
	// sections themselves are empty.
	ReloadNeed bool
}

// IsConfigEmpty returns true when the set carries nothing: no structured
// section (certs and crt-lists included) and no map snapshot.
func (c HaproxyConfDiffs) IsConfigEmpty() bool {
	return len(c.Maps) == 0 &&
		c.Created.IsConfigEmpty() && c.Updated.IsConfigEmpty() && c.Deleted.IsConfigEmpty()
}

// ObservedGenerationsByOwner builds the per-resource generations from the metadata of all Created
// and Updated frontends. Deleted frontends are excluded because their config is no longer
// active.
func (c HaproxyConfDiffs) ObservedGenerationsByOwner() ObservedGenerationsByOwner {
	result := make(ObservedGenerationsByOwner)
	for _, fe := range c.Created.Frontends {
		extractObservedGenerationsFromFrontend(fe, result)
	}
	for _, fe := range c.Updated.Frontends {
		extractObservedGenerationsFromFrontend(fe, result)
	}
	return result
}

// ObservedUIDsByOwner builds the per-resource UIDs from the metadata of all
// Created and Updated frontends. Its keys are the same owners as
// ObservedGenerationsByOwner, extracted from the same frontend metadata.
func (c HaproxyConfDiffs) ObservedUIDsByOwner() map[ObservedOwner]types.UID {
	result := make(map[ObservedOwner]types.UID)
	for _, fe := range c.Created.Frontends {
		extractObservedUIDsFromFrontend(fe, result)
	}
	for _, fe := range c.Updated.Frontends {
		extractObservedUIDsFromFrontend(fe, result)
	}
	return result
}

// ResourceFingerprint identifies the resources a diff set is built from, with
// the generation each was read at. It answers "is this the same input?" for a
// replay budget: an input that changed (a resource added, removed or edited) gets
// a fresh budget, while an unchanged one is suspended after a bounded number of
// attempts and retried once a minute until the input changes or the environment
// is repaired.
//
// It covers every section of the set, whatever the direction of the diff --
// created, updated or deleted -- because all of them carry the metadata that names
// their owners (FrontendMetaData / BackendMetaData).
func (c HaproxyConfDiffs) ResourceFingerprint() string {
	// Every section the set carries contributes its owners, whichever direction the
	// diff goes: a section to create, to update and to delete are all part of the
	// input this fingerprint identifies. ObservedGenerationsByOwner is not reused
	// here on purpose: it feeds the status stamping, where a deleted section must
	// not count, and that rule has nothing to do with the identity of the input.
	owners := make(ObservedGenerationsByOwner)
	for _, frontendsOfOneDirection := range []map[string]*models.Frontend{
		c.Created.Frontends, c.Updated.Frontends, c.Deleted.Frontends,
	} {
		for _, fe := range frontendsOfOneDirection {
			extractObservedGenerationsFromFrontend(fe, owners)
		}
	}
	for _, backendsOfOneDirection := range []map[string]*models.Backend{
		c.Created.Backends, c.Updated.Backends, c.Deleted.Backends,
	} {
		for _, be := range backendsOfOneDirection {
			extractObservedGenerationsFromBackend(be, owners)
		}
	}

	entriesOfTheFingerprint := make([]string, 0, len(owners))
	for owner, generation := range owners {
		entriesOfTheFingerprint = append(entriesOfTheFingerprint,
			fmt.Sprintf("%s|%s|%d", owner.Kind, owner.Key.String(), generation))
	}

	// Global and Defaults carry no owner metadata: their own content is what
	// changes when their CR is edited, so it must be part of the fingerprint. A fix
	// to a Defaults CR has to resume a suspended replay, and it is the typical cause
	// of a configuration HAProxy refuses. Only the created and updated directions
	// contribute: a deletion shows up as the merged set no longer carrying the
	// section, not as an entry of its own.
	for _, globalsOfOneDirection := range []map[string]*models.Global{
		c.Created.Globals, c.Updated.Globals,
	} {
		for sectionKey, globalSection := range globalsOfOneDirection {
			entriesOfTheFingerprint = append(entriesOfTheFingerprint,
				"global|"+sectionKey+"|"+renderForFingerprint(globalSection))
		}
	}
	for _, defaultsOfOneDirection := range []map[string]*models.Defaults{
		c.Created.Defaults, c.Updated.Defaults,
	} {
		for sectionKey, defaultsSection := range defaultsOfOneDirection {
			entriesOfTheFingerprint = append(entriesOfTheFingerprint,
				"defaults|"+sectionKey+"|"+renderForFingerprint(defaultsSection))
		}
	}

	// Map entries are sorted when the payload is built, so hashing them
	// identifies the input a retry would resend without rendering a file.
	for key, fileDiff := range c.Maps {
		mapEntries := []string{"maps", key.Frontend, key.File}
		for _, entry := range fileDiff.Entries {
			mapEntries = append(mapEntries, entry.Key, string(entry.Op), entry.Value)
		}
		entriesOfTheFingerprint = append(entriesOfTheFingerprint, strings.Join(mapEntries, "\x00"))
	}

	slices.Sort(entriesOfTheFingerprint)

	digest := sha256.Sum256([]byte(strings.Join(entriesOfTheFingerprint, "\n")))
	return hex.EncodeToString(digest[:])
}

// renderForFingerprint renders one section for the fingerprint. A marshal failure
// yields an empty string rather than dropping the entry, so the presence of the
// section still counts.
func renderForFingerprint(section any) string {
	by, err := json.Marshal(section)
	if err != nil {
		return ""
	}
	return string(by)
}

// extractObservedGenerationsFromFrontend reads every kind a frontend records, keeping the
// highest generation seen for each resource.
func extractObservedGenerationsFromFrontend(frontend *models.Frontend, generationsSeenSoFar ObservedGenerationsByOwner) {
	if frontend == nil {
		return
	}
	extractObservedGenerationsFromMetadata(frontend.Metadata, generationsSeenSoFar)
}

// extractObservedGenerationsFromBackend does the same for a backend, whose metadata records
// the routes it serves (BackendMetaData).
func extractObservedGenerationsFromBackend(backend *models.Backend, generationsSeenSoFar ObservedGenerationsByOwner) {
	if backend == nil {
		return
	}
	extractObservedGenerationsFromMetadata(backend.Metadata, generationsSeenSoFar)
}

// extractObservedGenerationsFromMetadata parses the HUG metadata of a section. After the
// JSON round-trip in the metadata builder, the structure is:
// { "<kind>": { "namespace/name": { "Generation": float64, "LinkID": string } } }.
func extractObservedGenerationsFromMetadata(
	sectionMetadata map[string]any, generationsSeenSoFar ObservedGenerationsByOwner,
) {
	if sectionMetadata == nil {
		return
	}
	hugMetadata, ok := sectionMetadata[metadata.UnifiedGatewayMetaDataKey]
	if !ok {
		return
	}
	serializedMetadata, err := json.Marshal(hugMetadata)
	if err != nil {
		return
	}
	// <kind> -> "namespace/name" -> fields of the owner record
	var ownersByKind map[string]map[string]map[string]any
	if err := json.Unmarshal(serializedMetadata, &ownersByKind); err != nil {
		return
	}
	for ownerKind, ownersOfThatKind := range ownersByKind {
		for ownerKey, ownerFields := range ownersOfThatKind {
			generationAsNumber, ok := ownerFields["Generation"]
			if !ok {
				continue
			}
			generationAsFloat, ok := generationAsNumber.(float64)
			if !ok {
				continue
			}
			namespacedName := parseNamespacedName(ownerKey)
			if namespacedName == (types.NamespacedName{}) {
				continue
			}
			owner := ObservedOwner{Kind: gatewayv1.Kind(ownerKind), Key: namespacedName}
			generationSeenBefore, alreadyRecorded := generationsSeenSoFar[owner]
			if !alreadyRecorded || int64(generationAsFloat) > generationSeenBefore {
				generationsSeenSoFar[owner] = int64(generationAsFloat)
			}
		}
	}
}

func extractObservedUIDsFromFrontend(frontend *models.Frontend, uidsByOwner map[ObservedOwner]types.UID) {
	if frontend == nil {
		return
	}
	hugMetadata, ok := frontend.Metadata[metadata.UnifiedGatewayMetaDataKey]
	if !ok {
		return
	}
	serializedMetadata, err := json.Marshal(hugMetadata)
	if err != nil {
		return
	}
	var ownersByKind map[string]map[string]map[string]any
	if err := json.Unmarshal(serializedMetadata, &ownersByKind); err != nil {
		return
	}
	for ownerKind, ownersOfThatKind := range ownersByKind {
		for ownerKey, ownerFields := range ownersOfThatKind {
			uidString, ok := ownerFields["UID"].(string)
			if !ok || uidString == "" {
				continue
			}
			namespacedName := parseNamespacedName(ownerKey)
			if namespacedName == (types.NamespacedName{}) {
				continue
			}
			uidsByOwner[ObservedOwner{Kind: gatewayv1.Kind(ownerKind), Key: namespacedName}] = types.UID(uidString)
		}
	}
}

func parseNamespacedName(s string) types.NamespacedName {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return types.NamespacedName{}
	}
	return types.NamespacedName{Namespace: parts[0], Name: parts[1]}
}

func (c HaproxyConfDiffs) Stats() string {
	return fmt.Sprintf(
		"Created/Updated/Deleted FE:[%d/%d/%d] BE[%d/%d/%d] Global[%d/%d/%d] Defaults[%d/%d/%d] Reload[%t]",
		len(c.Created.Frontends), len(c.Updated.Frontends), len(c.Deleted.Frontends),
		len(c.Created.Backends), len(c.Updated.Backends), len(c.Deleted.Backends),
		len(c.Created.Globals), len(c.Updated.Globals), len(c.Deleted.Globals),
		len(c.Created.Defaults), len(c.Updated.Defaults), len(c.Deleted.Defaults),
		c.ReloadNeed,
	)
}
