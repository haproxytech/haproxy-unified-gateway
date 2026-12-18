// Copyright 2026 HAProxy Technologies LLC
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

package haproxy

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/internal/ownercheck"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"k8s.io/apimachinery/pkg/types"
)

// appliedSections is the section-key set of the last committed configuration.
// It answers "does this section exist in the file?" without guessing, which is
// what turns a merged diff back into a create or an update.
type appliedSections struct {
	Frontends map[string]struct{}
	Backends  map[string]struct{}
	Globals   map[string]struct{}
	Defaults  map[string]struct{}
	Certs     map[string]struct{}
	CrtLists  map[string]struct{}
}

func newAppliedSections(s structured.Structured) appliedSections {
	return appliedSections{
		Frontends: keySet(s.Frontends),
		Backends:  keySet(s.Backends),
		Globals:   keySet(s.Globals),
		Defaults:  keySet(s.Defaults),
		Certs:     keySet(s.Certs),
		CrtLists:  keySet(s.CrtLists),
	}
}

func keySet[V any](m map[string]V) map[string]struct{} {
	keys := make(map[string]struct{}, len(m))
	for key := range m {
		keys[key] = struct{}{}
	}
	return keys
}

// commit records the sections a successfully applied set added or removed.
func (a *appliedSections) commit(d diffs.HaproxyConfDiffs) {
	a.Frontends = commitSections(a.Frontends, d.Created.Frontends, d.Updated.Frontends, d.Deleted.Frontends)
	a.Backends = commitSections(a.Backends, d.Created.Backends, d.Updated.Backends, d.Deleted.Backends)
	a.Globals = commitSections(a.Globals, d.Created.Globals, d.Updated.Globals, d.Deleted.Globals)
	a.Defaults = commitSections(a.Defaults, d.Created.Defaults, d.Updated.Defaults, d.Deleted.Defaults)
	a.Certs = commitSections(a.Certs, d.Created.Certs, d.Updated.Certs, d.Deleted.Certs)
	a.CrtLists = commitSections(a.CrtLists, d.Created.CrtLists, d.Updated.CrtLists, d.Deleted.CrtLists)
}

func commitSections[V any](
	applied map[string]struct{}, created, updated, deleted map[string]V,
) map[string]struct{} {
	if applied == nil {
		applied = map[string]struct{}{}
	}
	for key := range created {
		applied[key] = struct{}{}
	}
	for key := range updated {
		applied[key] = struct{}{}
	}
	for key := range deleted {
		delete(applied, key)
	}
	return applied
}

// merge is the bounded union of two diff sets, resolved against the committed
// configuration. The queue keeps at most one in-flight set and one pending set,
// so a burst of cycles during a long remote apply cannot grow without bound.
func merge(base, incoming diffs.HaproxyConfDiffs, applied appliedSections) diffs.HaproxyConfDiffs {
	merged := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(),
		Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}

	merged.Created.Frontends, merged.Updated.Frontends, merged.Deleted.Frontends = mergeSections(
		applied.Frontends,
		base.Created.Frontends, base.Updated.Frontends, base.Deleted.Frontends,
		incoming.Created.Frontends, incoming.Updated.Frontends, incoming.Deleted.Frontends,
	)
	merged.Created.Backends, merged.Updated.Backends, merged.Deleted.Backends = mergeSections(
		applied.Backends,
		base.Created.Backends, base.Updated.Backends, base.Deleted.Backends,
		incoming.Created.Backends, incoming.Updated.Backends, incoming.Deleted.Backends,
	)
	merged.Created.Globals, merged.Updated.Globals, merged.Deleted.Globals = mergeSections(
		applied.Globals,
		base.Created.Globals, base.Updated.Globals, base.Deleted.Globals,
		incoming.Created.Globals, incoming.Updated.Globals, incoming.Deleted.Globals,
	)
	merged.Created.Defaults, merged.Updated.Defaults, merged.Deleted.Defaults = mergeSections(
		applied.Defaults,
		base.Created.Defaults, base.Updated.Defaults, base.Deleted.Defaults,
		incoming.Created.Defaults, incoming.Updated.Defaults, incoming.Deleted.Defaults,
	)
	merged.Created.Certs, merged.Updated.Certs, merged.Deleted.Certs = mergeSections(
		applied.Certs,
		base.Created.Certs, base.Updated.Certs, base.Deleted.Certs,
		incoming.Created.Certs, incoming.Updated.Certs, incoming.Deleted.Certs,
	)
	merged.Created.CrtLists, merged.Updated.CrtLists, merged.Deleted.CrtLists = mergeSections(
		applied.CrtLists,
		base.Created.CrtLists, base.Updated.CrtLists, base.Deleted.CrtLists,
		incoming.Created.CrtLists, incoming.Updated.CrtLists, incoming.Deleted.CrtLists,
	)

	// The two strategies are independent: taking the incoming pair wholesale
	// would drop a strategy only the in-flight set carries.
	merged.MergeStrategies = diffs.MergeStrategies{
		Global:   firstNonEmpty(incoming.MergeStrategies.Global, base.MergeStrategies.Global),
		Defaults: firstNonEmpty(incoming.MergeStrategies.Defaults, base.MergeStrategies.Defaults),
	}
	merged.ReloadNeed = base.ReloadNeed || incoming.ReloadNeed
	merged.VirtualListenerNamesWithFrontendPolicy = unionStrings(
		base.VirtualListenerNamesWithFrontendPolicy, incoming.VirtualListenerNamesWithFrontendPolicy)
	merged.FrontendPolicyGenerations = latestGenerations(
		base.FrontendPolicyGenerations, incoming.FrontendPolicyGenerations)
	merged.Maps = mergeMaps(base.Maps, incoming.Maps)

	return merged
}

// mergeSections applies the merge table to one kind of section.
func mergeSections[V any](
	applied map[string]struct{},
	baseCreated, baseUpdated, baseDeleted map[string]V,
	incomingCreated, incomingUpdated, incomingDeleted map[string]V,
) (created, updated, deleted map[string]V) {
	created = copyMap(baseCreated)
	updated = copyMap(baseUpdated)
	deleted = copyMap(baseDeleted)

	// A newer creation replaces whatever direction the base had. It stays a
	// creation only if the section is not in the committed file.
	for key, value := range incomingCreated {
		delete(updated, key)
		delete(deleted, key)
		if _, exists := applied[key]; exists {
			updated[key] = value
		} else {
			created[key] = value
		}
	}

	// A newer update keeps a pending creation's direction (the API never saw it)
	// and carries the newest content; otherwise it supersedes a pending deletion.
	for key, value := range incomingUpdated {
		delete(deleted, key)
		if _, pendingCreation := created[key]; pendingCreation {
			created[key] = value
			continue
		}
		if _, exists := applied[key]; exists {
			updated[key] = value
		} else {
			created[key] = value
		}
	}

	// A newer deletion cancels a creation the API never saw; a deletion of a
	// section the file does not hold is a no-op.
	for key, value := range incomingDeleted {
		if _, pendingCreation := created[key]; pendingCreation {
			delete(created, key)
			delete(updated, key)
			continue
		}
		delete(updated, key)
		if _, exists := applied[key]; exists {
			deleted[key] = value
		}
	}

	// Normalize the surviving directions against the committed file.
	for key, value := range created {
		if _, exists := applied[key]; exists {
			updated[key] = value
			delete(created, key)
		}
	}
	for key, value := range updated {
		if _, exists := applied[key]; !exists {
			created[key] = value
			delete(updated, key)
		}
	}
	for key := range deleted {
		if _, exists := applied[key]; !exists {
			delete(deleted, key)
		}
	}

	return created, updated, deleted
}

// mergeMaps is a per-key union within each map file: the incoming entry
// replaces one for the same key, and every other pending entry is kept. Whole-
// file replacement would drop a pending change whenever a newer cycle touches a
// different key of the same file. Gate reset its map state when it sent the set,
// so a dropped entry is never re-emitted.
func mergeMaps(base, incoming map[diffs.MapKey]diffs.MapFileDiff) map[diffs.MapKey]diffs.MapFileDiff {
	if len(base) == 0 && len(incoming) == 0 {
		return nil
	}
	merged := make(map[diffs.MapKey]diffs.MapFileDiff, len(base)+len(incoming))
	maps.Copy(merged, base)
	for key, incomingDiff := range incoming {
		baseDiff, alreadyPresent := merged[key]
		if !alreadyPresent {
			merged[key] = incomingDiff
			continue
		}
		merged[key] = diffs.MapFileDiff{Entries: mergeMapEntries(baseDiff.Entries, incomingDiff.Entries)}
	}
	return merged
}

// mergeMapEntries unions two entry sets by key, the incoming entry winning, and
// keeps the result sorted so the payload stays deterministic.
// projectApplied returns the section set the in-flight set leaves behind once
// it commits. A pending set resolves its direction against it: the committed
// configuration alone does not yet include the in-flight changes, so without
// this an update of a just-created section, or a deletion of one, would be
// resolved the wrong way and never converge.
func projectApplied(applied appliedSections, inFlight diffs.HaproxyConfDiffs) appliedSections {
	return appliedSections{
		Frontends: projectSections(applied.Frontends,
			inFlight.Created.Frontends, inFlight.Updated.Frontends, inFlight.Deleted.Frontends),
		Backends: projectSections(applied.Backends,
			inFlight.Created.Backends, inFlight.Updated.Backends, inFlight.Deleted.Backends),
		Globals: projectSections(applied.Globals,
			inFlight.Created.Globals, inFlight.Updated.Globals, inFlight.Deleted.Globals),
		Defaults: projectSections(applied.Defaults,
			inFlight.Created.Defaults, inFlight.Updated.Defaults, inFlight.Deleted.Defaults),
		Certs: projectSections(applied.Certs,
			inFlight.Created.Certs, inFlight.Updated.Certs, inFlight.Deleted.Certs),
		CrtLists: projectSections(applied.CrtLists,
			inFlight.Created.CrtLists, inFlight.Updated.CrtLists, inFlight.Deleted.CrtLists),
	}
}

func projectSections[V any](
	applied map[string]struct{},
	created, updated, deleted map[string]V,
) map[string]struct{} {
	projected := make(map[string]struct{}, len(applied)+len(created)+len(updated))
	maps.Copy(projected, applied)
	for key := range created {
		projected[key] = struct{}{}
	}
	for key := range updated {
		projected[key] = struct{}{}
	}
	for key := range deleted {
		delete(projected, key)
	}
	return projected
}

func mergeMapEntries(base, incoming []diffs.MapEntryDiff) []diffs.MapEntryDiff {
	byKey := make(map[string]diffs.MapEntryDiff, len(base)+len(incoming))
	for _, entry := range base {
		byKey[entry.Key] = entry
	}
	for _, entry := range incoming {
		byKey[entry.Key] = entry
	}
	entries := make([]diffs.MapEntryDiff, 0, len(byKey))
	for _, entry := range byKey {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b diffs.MapEntryDiff) int {
		return strings.Compare(a.Key, b.Key)
	})
	return entries
}

func copyMap[V any](m map[string]V) map[string]V {
	copied := make(map[string]V, len(m))
	maps.Copy(copied, m)
	return copied
}

func unionStrings(first, second []string) []string {
	seen := make(map[string]struct{}, len(first)+len(second))
	union := make([]string, 0, len(first)+len(second))
	for _, values := range [][]string{first, second} {
		for _, value := range values {
			if _, exists := seen[value]; exists {
				continue
			}
			seen[value] = struct{}{}
			union = append(union, value)
		}
	}
	return union
}

func latestGenerations(
	first, second map[types.NamespacedName]int64,
) map[types.NamespacedName]int64 {
	latest := make(map[types.NamespacedName]int64, len(first)+len(second))
	for _, generations := range []map[types.NamespacedName]int64{first, second} {
		for key, generation := range generations {
			if previous, exists := latest[key]; !exists || generation > previous {
				latest[key] = generation
			}
		}
	}
	return latest
}

// applyLoop owns the recovery of the applier: at most one set is being applied
// and at most one is waiting, so a burst of cycles during a long remote apply
// cannot grow without bound. A set that keeps failing on an unchanged input is
// suspended for a bounded interval; a new set resumes it immediately.
type applyLoop struct {
	applied        appliedSections
	suspendedUntil time.Time

	inFlight *diffs.HaproxyConfDiffs
	pending  *diffs.HaproxyConfDiffs
	wake     chan struct{}

	apply      func(context.Context, diffs.HaproxyConfDiffs) error
	emit       func(diffs.HaproxyConfDiffs, error)
	now        func() time.Time
	retryDelay func(attempt int) time.Duration
	// beforeAttempt runs before every attempt; the applier resets its reload
	// recorder here so a reason from a failed attempt cannot leak into the next.
	beforeAttempt func()
	// afterIdle runs on the worker after every wake that finds it idle; the
	// pending-removal timer is its no-set producer. Keeping this work on the
	// worker serialises it with every apply and reload.
	afterIdle   func()
	fingerprint string

	attempts      int
	suspendAfter  int
	retryInterval time.Duration
	mu            sync.Mutex
}

func newApplyLoop(
	applied appliedSections,
	apply func(context.Context, diffs.HaproxyConfDiffs) error,
	emit func(diffs.HaproxyConfDiffs, error),
	now func() time.Time,
) *applyLoop {
	return &applyLoop{
		applied:       applied,
		wake:          make(chan struct{}, 1),
		apply:         apply,
		emit:          emit,
		now:           now,
		retryDelay:    func(attempt int) time.Duration { return time.Duration(1<<uint(attempt-1)) * time.Second },
		suspendAfter:  3,
		retryInterval: time.Minute,
	}
}

// enqueue adds a set without applying it. The receive side of the diff channel
// returns as soon as this returns, so an apply never blocks Gate.
func (l *applyLoop) enqueue(d diffs.HaproxyConfDiffs) {
	l.mu.Lock()
	switch {
	case l.inFlight == nil:
		l.inFlight = &d
	case l.suspendedLocked():
		merged := merge(*l.inFlight, d, l.applied)
		l.inFlight = &merged
		l.resetBudgetLocked()
	default:
		base := diffs.HaproxyConfDiffs{}
		if l.pending != nil {
			base = *l.pending
		}
		merged := merge(base, d, l.projectedAppliedLocked())
		l.pending = &merged
	}
	l.mu.Unlock()

	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *applyLoop) suspendedLocked() bool {
	return l.attempts >= l.suspendAfter
}

// projectedAppliedLocked is the section set the in-flight set will leave once
// it commits. Called with l.mu held.
func (l *applyLoop) projectedAppliedLocked() appliedSections {
	if l.inFlight == nil {
		return l.applied
	}
	return projectApplied(l.applied, *l.inFlight)
}

func (l *applyLoop) idle() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inFlight == nil && l.pending == nil
}

// resetBudgetLocked forgets the retry budget and any suspension deadline.
func (l *applyLoop) resetBudgetLocked() {
	l.attempts = 0
	l.fingerprint = ""
	l.suspendedUntil = time.Time{}
}

// mergePendingLocked folds a set that arrived while the in-flight one was
// failing into the attempt and gives it a fresh budget. Without this, a
// correction that lands inside the retry window waits behind a set that will
// never succeed. Called with l.mu held.
func (l *applyLoop) mergePendingLocked() bool {
	if l.pending == nil {
		return false
	}
	merged := merge(*l.inFlight, *l.pending, l.applied)
	l.inFlight = &merged
	l.pending = nil
	l.resetBudgetLocked()
	return true
}

// waitForIdle blocks until the queue is drained and no apply is in flight. It is
// the test-facing replacement for "the batch returned, so it was applied".
func (l *applyLoop) waitForIdle(ctx context.Context) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		if l.idle() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (l *applyLoop) run(ctx context.Context) {
	ownercheck.Claim(ownercheck.Applier)
	defer ownercheck.Release(ownercheck.Applier)
	for {
		l.mu.Lock()
		if l.inFlight == nil {
			l.mu.Unlock()
			if !l.wait(ctx, 0) {
				return
			}
			if l.afterIdle != nil {
				l.afterIdle()
			}
			continue
		}
		if l.suspendedLocked() {
			wait := l.suspendedUntil.Sub(l.now())
			if wait > 0 {
				l.mu.Unlock()
				if !l.wait(ctx, wait) {
					return
				}
				continue
			}
			// The retry interval elapsed: try once more, folding in any set that
			// arrived meanwhile (a correction is input the failed attempt missed).
			if !l.mergePendingLocked() {
				l.resetBudgetLocked()
			}
		}
		set := *l.inFlight
		l.mu.Unlock()

		if l.beforeAttempt != nil {
			l.beforeAttempt()
		}
		err := l.apply(ctx, set)
		l.emit(set, err)

		l.mu.Lock()
		if err == nil {
			l.applied.commit(set)
			l.inFlight = l.pending
			l.pending = nil
			l.resetBudgetLocked()
			l.mu.Unlock()
			continue
		}

		fingerprint := set.ResourceFingerprint()
		if fingerprint == l.fingerprint {
			l.attempts++
		} else {
			l.fingerprint = fingerprint
			l.attempts = 1
		}
		// A set that arrived during the failed attempt is the correction it was
		// waiting for: try it before spending the budget on the same input.
		if l.mergePendingLocked() {
			l.mu.Unlock()
			continue
		}
		if l.attempts >= l.suspendAfter {
			l.suspendedUntil = l.now().Add(l.retryInterval)
			l.mu.Unlock()
			continue
		}
		delay := l.retryDelay(l.attempts)
		l.mu.Unlock()

		if !l.wait(ctx, delay) {
			return
		}
	}
}

// wakeUp pings the worker without a set: the pending-removal timer uses it so
// the retry and any forced reload run on the worker goroutine.
func (l *applyLoop) wakeUp() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func firstNonEmpty(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// wait blocks until the delay elapses, a set is enqueued, or the context ends.
func (l *applyLoop) wait(ctx context.Context, delay time.Duration) bool {
	var timer <-chan time.Time
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		timer = t.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-l.wake:
		return true
	case <-timer:
		return true
	}
}
