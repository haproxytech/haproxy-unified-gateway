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
package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func sevenTests() []string {
	return []string{"A1", "A2", "A3", "A4", "A5", "A6", "A7"}
}

func mrJobSet(shards int) []JobSet {
	return []JobSet{{
		Name:   "conformance-MR-GW-API-1_7_0",
		Mode:   "sequential",
		Stage:  "conformance-tests",
		When:   whenMROrPush,
		Shards: shards,
	}}
}

func skippedBy(t *testing.T, legs []leg) map[string]int {
	t.Helper()
	skipped := map[string]int{}
	for _, l := range legs {
		for name := range strings.SplitSeq(l.SkipTests, ",") {
			if name != "" {
				skipped[name]++
			}
		}
	}
	return skipped
}

// TestBuildPipelineCoversEveryTestExactlyOnce is the safety net for the split:
// a test no shard runs would silently narrow what the pipeline checks.
func TestBuildPipelineCoversEveryTestExactlyOnce(t *testing.T) {
	p := buildPipeline(mrJobSet(3), sevenTests())
	require.Len(t, p.Legs, 3)

	skipped := skippedBy(t, p.Legs)
	for _, name := range sevenTests() {
		assert.Equal(t, 2, skipped[name], "test %s must be skipped by the two shards that do not own it", name)
	}
}

// A set that selects another harness mode carries its variables into every
// shard, and its forced skips apply even to the shard that owns the test.
func TestJobSetEnvAndForcedSkipsReachEveryShard(t *testing.T) {
	jobs := []JobSet{{
		Name:   "conformance-parallel-GW-API-1_7_0",
		Mode:   "shared",
		Stage:  "conformance-tests",
		When:   whenMROrPush,
		Shards: 2,
		Env: map[string]string{
			"HUG_TEST_NO_DEPLOYER": "1",
			"HUG_TEST_PARALLEL":    "1",
		},
		SkipTests: []string{"A1"},
	}}
	p := buildPipeline(jobs, sevenTests())
	require.Len(t, p.Legs, 2)

	for _, l := range p.Legs {
		assert.Equal(t, "1", l.Env["HUG_TEST_NO_DEPLOYER"])
		assert.Equal(t, "1", l.Env["HUG_TEST_PARALLEL"])
		assert.Contains(t, strings.Split(l.SkipTests, ","), "A1",
			"the set's forced skip must apply to shard %s too", l.Name)
	}

	content, err := render(p)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(content), &parsed))
	for _, name := range []string{
		"conformance-parallel-GW-API-1_7_0:1/2",
		"conformance-parallel-GW-API-1_7_0:2/2",
	} {
		job, ok := parsed[name].(map[string]any)
		require.True(t, ok, "job %q missing", name)
		variables, ok := job["variables"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "1", variables["HUG_TEST_NO_DEPLOYER"])
		assert.Equal(t, "1", variables["HUG_TEST_PARALLEL"])
		assert.Equal(t, "shared", variables["HUG_TEST_MODE"])
		assert.Contains(t, variables["CONFORMANCE_SKIP_TESTS"], "A1")
	}
}

// A set that runs beside another in the same pipeline names its own result
// files, so shard numbers restarting at 1 cannot collide, and it can ask for a
// failure notification.
func TestLabelledSetNamesItsResultFilesAndCanNotify(t *testing.T) {
	jobs := []JobSet{{
		Name:            "conformance-parallel-GW-API-1_7_0",
		Mode:            "shared",
		Stage:           "conformance-tests",
		When:            whenScheduleNightly,
		Shards:          1,
		AllowFailure:    true,
		ShardLabel:      "parallel",
		NotifyOnFailure: true,
	}}
	p := buildPipeline(jobs, sevenTests())
	require.Len(t, p.Legs, 1)
	assert.Equal(t, "parallel", p.Legs[0].Label)

	content, err := render(p)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(content), &parsed))
	job, ok := parsed["conformance-parallel-GW-API-1_7_0:1/1"].(map[string]any)
	require.True(t, ok)
	variables, ok := job["variables"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "parallel", variables["CONFORMANCE_SHARD"])
	assert.Equal(t, "shared", variables["HUG_TEST_MODE"])
	assert.Equal(t, "1", variables["CONFORMANCE_NOTIFY_ON_FAILURE"])
}

// An unlabelled set keeps the numeric shard in its file names and asks for no
// notification: the nightly diff reports the per-Gateway runs.
func TestUnlabelledSetKeepsNumericShardsAndDoesNotNotify(t *testing.T) {
	p := buildPipeline(mrJobSet(2), sevenTests())
	require.Len(t, p.Legs, 2)
	for _, l := range p.Legs {
		assert.False(t, l.NotifyOnFailure)
		assert.Equal(t, l.Shard, l.Label)
	}

	content, err := render(p)
	require.NoError(t, err)
	assert.NotContains(t, content, "CONFORMANCE_NOTIFY_ON_FAILURE")
}

func TestResultLabelAppendsTheShardWhenALabelledSetHasSeveral(t *testing.T) {
	assert.Equal(t, "3", resultLabel("", 2, 3))
	assert.Equal(t, "parallel", resultLabel("parallel", 0, 1))
	assert.Equal(t, "parallel-2", resultLabel("parallel", 1, 3))
}

func TestShardTestsDealsRoundRobin(t *testing.T) {
	assert.Equal(t, [][]string{{"A1", "A4", "A7"}, {"A2", "A5"}, {"A3", "A6"}}, shardTests(sevenTests(), 3))
}

func TestShardTestsDropsEmptyShards(t *testing.T) {
	shards := shardTests(sevenTests(), 10)
	assert.Len(t, shards, 7)
	assert.Equal(t, [][]string{{"A1"}, {"A2"}, {"A3"}, {"A4"}, {"A5"}, {"A6"}, {"A7"}}, shards)
}

func TestRenderOneJobPerShardAsValidYAML(t *testing.T) {
	p := buildPipeline(mrJobSet(3), sevenTests())
	content, err := render(p)
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(content), &parsed), "rendered pipeline must be valid YAML")
	assert.Equal(t, []any{"conformance-tests"}, parsed["stages"])
	assert.Equal(t, []any{map[string]any{"local": ".gitlab/.conformance.yml"}}, parsed["include"])

	for _, l := range p.Legs {
		job, ok := parsed[l.Name].(map[string]any)
		require.True(t, ok, "job %q missing from the rendered pipeline", l.Name)
		assert.Equal(t, ".conformance-shard", job["extends"])
		variables, ok := job["variables"].(map[string]any)
		require.True(t, ok, "job %q has no variables", l.Name)
		assert.Equal(t, l.SkipTests, variables["CONFORMANCE_SKIP_TESTS"])
		assert.Equal(t, l.Shard, variables["CONFORMANCE_SHARD"])
	}
	assert.Len(t, parsed, 3+2, "three jobs plus include and stages")
}

// TestNightlySetRendersShardsAndReport covers what the nightly run needs: shards
// that may fail, and a report job after them that merges and diffs.
func TestNightlySetRendersShardsAndReport(t *testing.T) {
	jobs := []JobSet{{
		Name:         "conformance-GW-API-1_7_0",
		Mode:         "sequential",
		Stage:        "conformance-tests",
		When:         whenScheduleNightly,
		Shards:       2,
		AllowFailure: true,
		Report:       true,
	}}
	p := buildPipeline(jobs, sevenTests())
	require.Len(t, p.Legs, 2)
	require.Len(t, p.Reports, 1)
	assert.Equal(t, []string{"conformance-tests", "conformance-report"}, p.Stages)
	for _, l := range p.Legs {
		assert.True(t, l.AllowFailure, "a nightly shard must not fail the pipeline")
	}

	content, err := render(p)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(content), &parsed))

	shard, ok := parsed["conformance-GW-API-1_7_0:1/2"].(map[string]any)
	require.True(t, ok, "the first nightly shard must be rendered")
	assert.Equal(t, true, shard["allow_failure"])

	report, ok := parsed["conformance-report"].(map[string]any)
	require.True(t, ok, "the nightly set must render a report job")
	assert.Equal(t, "conformance-report", report["stage"])
	rules, ok := report["rules"].([]any)
	require.True(t, ok, "the report job must declare rules")
	first, ok := rules[0].(map[string]any)
	require.True(t, ok, "the report job's first rule must be a mapping")
	assert.Equal(t, "always", first["when"], "the report must run even when a shard failed")
	assert.Contains(t, content, `conformance-junit-[0-9]+\.[0-9]+\.[0-9]+-[0-9]+\.xml`,
		"the report merges the unlabelled numbered shards only, not a labelled run")
	assert.NotContains(t, content, "conformance-junit-*-[0-9]*.xml",
		"a broad glob would also merge labelled shard files such as -flat-storage-1.xml")
}

func TestOnlyReportSetsGetAReportJob(t *testing.T) {
	assert.Empty(t, buildPipeline(mrJobSet(6), sevenTests()).Reports)
}

func TestRenderWithoutJobsKeepsThePipelineValid(t *testing.T) {
	content, err := render(buildPipeline(nil, sevenTests()))
	require.NoError(t, err)

	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(content), &parsed))
	_, ok := parsed["conformance-no-jobs"].(map[string]any)
	assert.True(t, ok, "a child pipeline with no jobs is invalid, so a no-op job must be rendered")
}

func TestSuiteTestsArePresentAndUnique(t *testing.T) {
	names := suiteTestNames()
	require.NotEmpty(t, names)

	seen := map[string]bool{}
	for _, name := range names {
		assert.False(t, seen[name], "test %s appears twice in the suite; sharding keys on the short name", name)
		seen[name] = true
	}
}
