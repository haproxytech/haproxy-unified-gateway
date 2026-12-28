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

package find_route_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/test/lua/internal/harness"
)

// parseRoute pulls route= out of the response body produced by the lf-string
// "route=%[var(txn.route)] blr=...".
func parseRoute(body string) string {
	for part := range strings.FieldsSeq(body) {
		if after, ok := strings.CutPrefix(part, "route="); ok {
			return after
		}
	}
	return ""
}

// loadCases reads a 5-column space-separated testcase file.
// Columns: name  path  lr_exact  lr_wild  want
// "-" in any column means empty string.
func loadCases(t *testing.T, filename string) []struct{ name, path, exact, wild, want string } {
	t.Helper()
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("read %s: %v", filename, err)
	}
	var cases []struct{ name, path, exact, wild, want string }
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 5 {
			t.Fatalf("malformed line in %s (want 5 fields): %q", filename, line)
		}
		denil := func(s string) string {
			if s == "-" {
				return ""
			}
			return s
		}
		cases = append(cases, struct{ name, path, exact, wild, want string }{
			f[0], f[1], denil(f[2]), denil(f[3]), denil(f[4]),
		})
	}
	return cases
}

func TestFindRoute_SingleSource(t *testing.T) {
	h := harness.New(t, "haproxy.cfg")
	for _, tc := range loadCases(t, "testcases/single_source.map") {
		t.Run(tc.name, func(t *testing.T) {
			_, body := h.Get(t, tc.path, "X-LR-Exact", tc.exact, "X-LR-Wild", tc.wild)
			if got := parseRoute(body); got != tc.want {
				t.Errorf("path=%s exact=%q wild=%q\n got route=%q\nwant route=%q\nbody: %s",
					tc.path, tc.exact, tc.wild, got, tc.want, body)
			}
		})
	}
}

func TestFindRoute_DualSource(t *testing.T) {
	h := harness.New(t, "haproxy.cfg")
	for _, tc := range loadCases(t, "testcases/dual_source.map") {
		t.Run(tc.name, func(t *testing.T) {
			_, body := h.Get(t, tc.path, "X-LR-Exact", tc.exact, "X-LR-Wild", tc.wild)
			if got := parseRoute(body); got != tc.want {
				t.Errorf("%s\n  path=%s exact=%q wild=%q\n  got route=%q\n  want route=%q\n  body: %s",
					tc.name, tc.path, tc.exact, tc.wild, got, tc.want, body)
			}
		})
	}
}

func TestFindRoute_BLRSetEvenOnMiss(t *testing.T) {
	// txn.base_listener_route is written even with no path match, so logs can
	// show what was attempted.
	h := harness.New(t, "haproxy.cfg")
	_, body := h.Get(t, "/totally-unknown", "X-LR-Exact", "lr1")
	if !strings.Contains(body, "blr=lr1/totally-unknown") {
		t.Errorf("expected blr to record the attempt; got: %s", body)
	}
	if got := parseRoute(body); got != "" {
		t.Errorf("expected no route; got %q", got)
	}
}

func TestFindRoute_NoInputs(t *testing.T) {
	// With neither listener-route var set, find_route returns early.
	h := harness.New(t, "haproxy.cfg")
	_, body := h.Get(t, "/anything")
	if got := parseRoute(body); got != "" {
		t.Errorf("expected no route; got %q", got)
	}
}

func TestFindRoute_RuntimeSocketUpdate(t *testing.T) {
	// `set map` over the runtime socket proves find_route reads the live
	// in-memory pat_ref (not the disk file). Lookups are served from
	// per-thread indexes with a TTL, so updates land within the TTL rather
	// than on the very next request.
	const indexTTL = 2 * time.Second // route.lua MAP_INDEX_TTL is 1s
	h := harness.New(t, "haproxy.cfg")

	_, body := h.Get(t, "/exact", "X-LR-Exact", "lr1")
	if got := parseRoute(body); got != "be_exact_r1" {
		t.Fatalf("baseline wrong: route=%q body=%s", got, body)
	}

	out := h.Socket(t, "set map "+h.Dir+"/maps/fe/path_exact.map lr1/exact be_runtime_overridden")
	if strings.Contains(out, "error") || strings.Contains(out, "Unknown") {
		t.Fatalf("set map failed: %s", out)
	}

	time.Sleep(indexTTL)
	_, body = h.Get(t, "/exact", "X-LR-Exact", "lr1")
	if got := parseRoute(body); got != "be_runtime_overridden" {
		t.Errorf("after set map: got route=%q want be_runtime_overridden\nbody: %s", got, body)
	}

	out = h.Socket(t, "add map "+h.Dir+"/maps/fe/path_prefix.map lr1/runtime/ be_runtime_added")
	if strings.Contains(out, "error") {
		t.Fatalf("add map failed: %s", out)
	}
	time.Sleep(indexTTL)
	_, body = h.Get(t, "/runtime/anything", "X-LR-Exact", "lr1")
	if got := parseRoute(body); got != "be_runtime_added" {
		t.Errorf("after add map: got route=%q want be_runtime_added\nbody: %s", got, body)
	}
}

func TestFindRoute_MultiCandidate(t *testing.T) {
	// A single listener-route variable can carry a comma-separated list when
	// multiple HTTPRoutes attach to the same listener+host.
	// Cases are loaded from testcases/multi_candidate.map:
	//   path  lr_exact_csv  want_route  want_blr
	h := harness.New(t, "haproxy.cfg")

	raw, err := os.ReadFile("testcases/multi_candidate.map")
	if err != nil {
		t.Fatalf("read multi_candidate.map: %v", err)
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 {
			t.Fatalf("malformed multi_candidate.map line (want 4 fields): %q", line)
		}
		path, lrCsv, wantRoute, wantBLR := f[0], f[1], f[2], f[3]
		t.Run(path, func(t *testing.T) {
			_, body := h.Get(t, path, "X-LR-Exact", lrCsv)
			if got := parseRoute(body); got != wantRoute {
				t.Errorf("lr=%q: got route=%q want %q; body: %s", lrCsv, got, wantRoute, body)
			}
			if !strings.Contains(body, "blr="+wantBLR) {
				t.Errorf("lr=%q: expected blr=%s; body: %s", lrCsv, wantBLR, body)
			}
		})
	}
}

// TestFindRoute_MultiListenerFallback covers the merged-frontend case: the
// native rules concatenate the whole comma-joined listener candidate list
// into their lookup keys, so both LR vars arrive empty and find_route must
// resolve the listener candidates itself — one exact and one longest-wildcard
// listener-route lookup per candidate — and feed the union into the same
// scoring. Single-listener frontends never take this path.
func TestFindRoute_MultiListenerFallback(t *testing.T) {
	h := harness.New(t, "haproxy.cfg")
	raw, err := os.ReadFile("testcases/multi_listener.map")
	if err != nil {
		t.Fatalf("read testcases/multi_listener.map: %v", err)
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 5 {
			t.Fatalf("malformed line in testcases/multi_listener.map (want 5 fields): %q", line)
		}
		name, urlPath, host, listeners, want := f[0], f[1], f[2], f[3], f[4]
		if want == "-" {
			want = ""
		}
		t.Run(name, func(t *testing.T) {
			_, body := h.Get(t, urlPath, "Host", host, "X-Listeners", listeners)
			if got := parseRoute(body); got != want {
				t.Errorf("path=%s host=%s listeners=%s\n got route=%q\nwant route=%q\nbody: %s",
					urlPath, host, listeners, got, want, body)
			}
		})
	}

	// With the LR vars set, the native resolution wins: the fallback must
	// not override it.
	_, body := h.Get(t, "/exact", "Host", "foo.example.com", "X-Listeners", "l1,l2", "X-LR-Exact", "lr2")
	if got := parseRoute(body); got != "be_exact_r2" {
		t.Errorf("native LR var must take precedence: got route=%q want be_exact_r2\nbody: %s", got, body)
	}
}

// TestFindRoute_IndexRebuildUnderGC guards against a HAProxy self-deadlock:
// the patref iterator holds the map lock while pushing strings, and a GC
// step there finalizes an earlier iterator that takes the same lock. Keys
// longer than 40 bytes allocate on every push, so index rebuilds reach it.
func TestFindRoute_IndexRebuildUnderGC(t *testing.T) {
	const indexTTL = 1100 * time.Millisecond // route.lua MAP_INDEX_TTL is 1s
	h := harness.New(t, "haproxy.cfg")

	pad := strings.Repeat("x", 60)
	for i := range 2000 {
		out := h.Socket(t, fmt.Sprintf("add map %s/maps/fe/path_prefix.map lr1/gc/%s/%d/ be_%s_%d", h.Dir, pad, i, pad, i))
		if strings.Contains(out, "error") {
			t.Fatalf("add map failed: %s", out)
		}
	}

	// Each round expires the per-thread indexes, then spreads requests over
	// the threads so each one rebuilds with a finished iterator to collect.
	for range 4 {
		time.Sleep(indexTTL)
		for range 64 {
			_, body := h.Get(t, "/gc/"+pad+"/7/x", "X-LR-Exact", "lr1")
			if got, want := parseRoute(body), "be_"+pad+"_7"; got != want {
				t.Fatalf("got route=%q want %q\nbody: %s", got, want, body)
			}
		}
	}
}
