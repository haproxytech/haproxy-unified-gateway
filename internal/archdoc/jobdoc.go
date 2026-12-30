// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package archdoc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	checksDocPath = "documentation/applier-compatibility.md"
	checksBegin   = "<!-- BEGIN GENERATED: applier compatibility checks -->"
	checksEnd     = "<!-- END GENERATED: applier compatibility checks -->"
)

// JobCheck describes one check run by the applier-compatibility CI job. The
// registry below is the source of truth for the generated section in
// documentation/applier-compatibility.md.
type JobCheck struct {
	Title     string
	Run       string
	Verifies  string
	FailsWhen string
	Fix       string
	Tests     []string
}

var jobChecks = []JobCheck{
	{
		Title: "Gate isolation",
		Tests: []string{"TestGateDoesNotImportApplierPackages", "TestApplyQueueDoesNotImportGatePackages"},
		Run:   "go test ./internal/archtest/...",
		Verifies: "Gate (`k8s/gate/...`) has no HAProxy client, runtime socket or reload " +
			"access: it never imports `hug/haproxy` (including `api` and `process`) or " +
			"`hug/reload`. The apply queue merge/retry logic stays free of tree, status, " +
			"handler, store and references code.",
		FailsWhen: "a Gate file imports an applier package, or `hug/haproxy/applyqueue.go` " +
			"imports a Gate state package; the error names the file and line.",
		Fix: "Keep Gate data-only. Return results through the diff/result contract " +
			"(`k8s/gate/haproxy/diffs`) instead of calling the applier.",
	},
	{
		Title: "Applier isolation",
		Tests: []string{"TestApplierDoesNotImportGateState"},
		Run:   "go test ./internal/archtest/...",
		Verifies: "The applier (`hug/haproxy/...`) consumes the diff/result contract only: " +
			"it never imports Gate state packages (`k8s/gate/tree`, `status`, `handler`, " +
			"`store`, `references`, `controller`, `events`, `index`).",
		FailsWhen: "an applier file imports a Gate state package; the error names the " +
			"importing file and line.",
		Fix: "Move the shared value type to the leaf contract package " +
			"(`k8s/gate/haproxy/contract`) or define it in `diffs`, then import that.",
	},
	{
		Title: "Diff contract dependencies",
		Tests: []string{"TestContractPackageIsLeaf", "TestDiffContractDoesNotUseStateOrApplierTypes"},
		Run:   "go test ./internal/archtest/...",
		Verifies: "The leaf `k8s/gate/haproxy/contract` package imports no package of this " +
			"module, and the `diffs` contract package imports no Gate state or applier " +
			"package; no `HaproxyConfDiffs`/`HaproxyConfResult` field type or alias in " +
			"`diffs` resolves to a type from those packages.",
		FailsWhen: "the contract package imports a module package, `diffs` imports a " +
			"forbidden package, or a contract field/alias uses a forbidden type; the " +
			"error names the file, field and package.",
		Fix: "Declare plain data types in `contract` or `diffs` and expose them from " +
			"`tree` as aliases, as done for `ObservedOwner`.",
	},
	{
		Title: "Gate/applier contract documentation",
		Tests: []string{"TestApplyArchitectureDocumentIsCurrent"},
		Run:   "go test ./internal/archtest/... && go run ./cmd/arch-doc-check && go run ./cmd/arch-doc-gen -check",
		Verifies: "Every exported field of `HaproxyConfDiffs` and `HaproxyConfResult` has a " +
			"Go doc comment; the generated `Gate/applier contract` section of " +
			"`documentation/apply-architecture.md` matches those Go docs; every queue state " +
			"field of `applyLoop` is documented there; source-map paths exist; backticked " +
			"identifiers resolve; goroutines and channels in the apply path are documented.",
		FailsWhen: "a contract field lacks a Go doc comment, the generated contract " +
			"section is stale, a queue state field or goroutine/channel is undocumented, " +
			"a backticked identifier or source-map path is missing.",
		Fix: "Add the Go doc comment on the field, then run `task generate-arch-doc` (or " +
			"`task generate`) and commit the result. For queue state and behaviour changes, " +
			"update `documentation/apply-architecture.md` in the same commit.",
	},
	{
		Title: "Result collector scope",
		Tests: []string{"TestCollectorCallsOnlyQueueOperations"},
		Run:   "go test ./internal/archtest/...",
		Verifies: "`collectApplyResults` in `k8s/gate/handler/batch.go` only receives " +
			"results, appends them to `pendingResults` under the mutex and rings " +
			"`resultsReady`.",
		FailsWhen: "the collector references any selector or calls anything outside the " +
			"allowed queue operations; the error names the offending reference and line.",
		Fix: "Keep the collector a minimal queueing loop; apply results to the tree on the " +
			"batch goroutine during `applyBatchFeedback`.",
	},
	{
		Title: "Apply order and fault injection",
		Tests: []string{"TestApplyOrderInvariants", "TestWriteFailurePreventsCommit", "TestCommitFailureRunsNoPostCommitWork"},
		Run:   "go test ./hug/haproxy/...",
		Verifies: "Panicking recording fakes enforce the documented apply order: map and " +
			"certificate files are written before the commit; configuration edits stay " +
			"inside the transaction; deletions, cleanup and process actions happen after " +
			"the commit; reload is last. A failed file write never starts the transaction, " +
			"and a refused commit runs no post-commit work.",
		FailsWhen: "a fake panics with an `order:` message, or the recorded sequence differs " +
			"from the documented order.",
		Fix: "Restore the order in `applyCfgUpdates`, `applyFilesBeforeCommit` and " +
			"`cleanupCommittedState`; see `documentation/apply-architecture.md`.",
	},
	{
		Title: "Goroutine ownership",
		Tests: []string{"TestCollectorDoesNotMutateTree", "TestOffOwnerTreeCheckPanics", "TestWorkerOwnsRuntimeCalls"},
		Run:   "go test -tags ownercheck ./hug/haproxy/... ./k8s/gate/handler/... ./k8s/gate/tree/...",
		Verifies: "With the `ownercheck` build tag, the batch goroutine claims the GateTree " +
			"and the applier worker claims runtime/process access; probing records the " +
			"touching goroutine and a touch from another goroutine panics.",
		FailsWhen: "a test panics with `ownership: GateTree touched by goroutine ...` or " +
			"`ownership: <domain> touched by goroutine ...`.",
		Fix: "Run the work on its owner: tree mutations on the batch goroutine, runtime / " +
			"config transaction / process calls on the applier worker.",
	},
	{
		Title: "Race detector",
		Tests: []string{},
		Run:   "CGO_ENABLED=1 go test -race ./hug/haproxy/... ./k8s/gate/handler/...",
		Verifies: "The apply-loop, queue, server reconciliation and handler tests run under " +
			"the Go race detector.",
		FailsWhen: "the race detector reports a data race between two goroutines.",
		Fix: "Respect the ownership split instead of adding locks: only the batch goroutine " +
			"touches the GateTree and only the applier worker touches the runtime socket, " +
			"config transaction and process.",
	},
}

// GenerateChecks renders the job checks section from the registry and verifies
// every named test exists in the tree.
func GenerateChecks(root string) (string, []string) {
	var problems []string
	idents, err := collectIdentifiers(root)
	if err != nil {
		return "", []string{fmt.Sprintf("scan identifiers: %v", err)}
	}
	var b strings.Builder
	for _, check := range jobChecks {
		for _, testName := range check.Tests {
			if !idents[testName] {
				problems = append(problems, fmt.Sprintf(
					"internal/archdoc/jobdoc.go: check %q references missing test %s", check.Title, testName))
			}
		}
		_, _ = fmt.Fprintf(&b, "### %s\n\n", check.Title)
		_, _ = fmt.Fprintf(&b, "- **Verifies:** %s\n", check.Verifies)
		_, _ = fmt.Fprintf(&b, "- **Fails when:** %s\n", check.FailsWhen)
		_, _ = fmt.Fprintf(&b, "- **To fix:** %s\n", check.Fix)
		if len(check.Tests) > 0 {
			quoted := make([]string, 0, len(check.Tests))
			for _, testName := range check.Tests {
				quoted = append(quoted, "`"+testName+"`")
			}
			_, _ = fmt.Fprintf(&b, "- **Tests:** %s\n", strings.Join(quoted, ", "))
		}
		_, _ = fmt.Fprintf(&b, "- **Run:** `%s`\n\n", check.Run)
	}
	return strings.TrimRight(b.String(), "\n"), problems
}

func checkJobDoc(root string) []string {
	path := filepath.Join(root, checksDocPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		return []string{fmt.Sprintf("read %s: %v", checksDocPath, err)}
	}
	body, problems := GenerateChecks(root)
	if len(problems) > 0 {
		return problems
	}
	current, err := generatedBody(string(raw), checksBegin, checksEnd)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", checksDocPath, err)}
	}
	if current != body {
		return []string{fmt.Sprintf(
			"%s: applier-compatibility checks section is out of date; run `task generate-arch-doc`", checksDocPath)}
	}
	return nil
}
