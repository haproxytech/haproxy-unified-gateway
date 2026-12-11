package haproxy

import (
	"io"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestSanitizeRegexp(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "no dots",
			input:    "abc",
			expected: "abc",
		},
		{
			name:     "single dot",
			input:    "a.b",
			expected: "a\\.b",
		},
		{
			name:     "multiple dots",
			input:    "a.b.c",
			expected: "a\\.b\\.c",
		},
		{
			name:     "dot star",
			input:    "a.*b",
			expected: "a.*b",
		},
		{
			name:     "dot star and single dot",
			input:    "a.*b.c",
			expected: "a.*b\\.c",
		},
		{
			name:     "single dot and dot star",
			input:    "a.b.*c",
			expected: "a\\.b.*c",
		},
		{
			name:     "starts with dot",
			input:    ".abc",
			expected: "\\.abc",
		},
		{
			name:     "starts with dot star",
			input:    ".*abc",
			expected: ".*abc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitizeRegexp(tt.input)
			if got != tt.expected {
				t.Errorf("sanitizeRegexp(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// TestResolveEntry covers the pathMatch × hostKind combinations and guards
// against regressions where wildcard-host + exact-path entries were silently
// dropped into a dead `domainWildcard` bucket that was never applied to any
// map file.
func TestResolveEntry(t *testing.T) {
	ptr := func(s gatewayv1.PathMatchType) *gatewayv1.PathMatchType { return &s }
	strPtr := func(s string) *string { return &s }

	type bucket int
	const (
		bucketExact bucket = iota
		bucketPrefix
		bucketRegex
	)

	tests := []struct {
		name       string
		hostname   string
		pathType   gatewayv1.PathMatchType
		path       string
		nilPath    bool // leave match.Path nil to exercise default-path handling
		wantBucket bucket
		wantKey    maps.EntryKey
	}{
		{
			name:       "exact-path exact-host",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchExact,
			path:       "/foo",
			wantBucket: bucketExact,
			wantKey:    maps.EntryKey{Hostname: "example.com", Path: "/foo"},
		},
		{
			name:       "exact-path wildcard-host falls through to exact bucket",
			hostname:   "*.example.com",
			pathType:   gatewayv1.PathMatchExact,
			path:       "/foo",
			wantBucket: bucketExact,
			wantKey:    maps.EntryKey{Hostname: ".example.com", Path: "/foo"},
		},
		{
			name:       "prefix-path exact-host",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchPathPrefix,
			path:       "/foo",
			wantBucket: bucketPrefix,
			wantKey:    maps.EntryKey{Hostname: "example.com", Path: "/foo"},
		},
		{
			name:       "prefix-path wildcard-host",
			hostname:   "*.example.com",
			pathType:   gatewayv1.PathMatchPathPrefix,
			path:       "/foo",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `\.example\.com`, Path: "/foo.*"},
		},
		{
			name:       "regex-path exact-host",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchRegularExpression,
			path:       "/foo",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `^example\.com`, Path: "(/foo)"},
		},
		{
			// Alternation must stay inside the group: unwrapped, the second
			// alternative would match on its own, for any route.
			name:       "regex-path alternation stays grouped",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchRegularExpression,
			path:       "/x|/y",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `^example\.com`, Path: "(/x|/y)"},
		},
		{
			// The path is the user's regex: an escaped dot stays escaped.
			name:       "regex-path escaped dot is kept",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchRegularExpression,
			path:       `/.*\.php`,
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `^example\.com`, Path: `(/.*\.php)`},
		},
		{
			name:       "regex-path plain dot stays a wildcard",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchRegularExpression,
			path:       "/a.b",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `^example\.com`, Path: "(/a.b)"},
		},
		{
			name:       "regex-path wildcard-host",
			hostname:   "*.example.com",
			pathType:   gatewayv1.PathMatchRegularExpression,
			path:       "/foo",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `\.example\.com`, Path: "(/foo)"},
		},
		{
			// nil match.Path → defaults to path="/" and type=PathPrefix
			name:       "nil path defaults to slash prefix exact-host",
			hostname:   "example.com",
			nilPath:    true,
			wantBucket: bucketPrefix,
			wantKey:    maps.EntryKey{Hostname: "example.com", Path: "/"},
		},
		{
			// regex path that starts with "^" — the caret must be stripped before sanitization
			name:       "regex-path with leading caret exact-host",
			hostname:   "example.com",
			pathType:   gatewayv1.PathMatchRegularExpression,
			path:       "^/foo",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `^example\.com`, Path: "(/foo)"},
		},
		{
			// root path "/" with prefix type and wildcard host → path becomes "/.*"
			name:       "prefix-path root wildcard-host",
			hostname:   "*.example.com",
			pathType:   gatewayv1.PathMatchPathPrefix,
			path:       "/",
			wantBucket: bucketRegex,
			wantKey:    maps.EntryKey{Hostname: `\.example\.com`, Path: "/.*"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newDesiredBackendsMaps()
			var match gatewayv1.HTTPRouteMatch
			if !tt.nilPath {
				match = gatewayv1.HTTPRouteMatch{
					Path: &gatewayv1.HTTPPathMatch{
						Type:  ptr(tt.pathType),
						Value: strPtr(tt.path),
					},
				}
			}
			innerMap, key := d.resolveEntry(tt.hostname, match)

			if key != tt.wantKey {
				t.Errorf("resolveEntry key = %+v, want %+v", key, tt.wantKey)
			}
			if innerMap == nil {
				t.Fatal("resolveEntry returned nil inner map")
			}

			buckets := map[bucket]map[maps.EntryKey]map[string]*maps.WeightedValue{
				bucketExact:  d.exact,
				bucketPrefix: d.prefix,
				bucketRegex:  d.regex,
			}
			for b, m := range buckets {
				_, present := m[tt.wantKey]
				if b == tt.wantBucket {
					if !present {
						t.Errorf("key %+v missing from expected bucket %d", tt.wantKey, b)
					}
				} else if present {
					t.Errorf("key %+v leaked into unexpected bucket %d", tt.wantKey, b)
				}
			}
		})
	}
}

// TestResolveEntryLazyInit verifies that two calls with the same hostname+match
// return the same inner-map instance (lazy initialisation must not replace an
// already-populated map).
func TestResolveEntryLazyInit(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	ptr := func(s gatewayv1.PathMatchType) *gatewayv1.PathMatchType { return &s }

	d := newDesiredBackendsMaps()
	match := gatewayv1.HTTPRouteMatch{
		Path: &gatewayv1.HTTPPathMatch{
			Type:  ptr(gatewayv1.PathMatchPathPrefix),
			Value: strPtr("/bar"),
		},
	}

	m1, _ := d.resolveEntry("example.com", match)
	w := int32(100)
	m1["backend-a"] = &maps.WeightedValue{ValueName: "backend-a", Weight: &w}

	m2, _ := d.resolveEntry("example.com", match)
	if m2["backend-a"] == nil {
		t.Error("second resolveEntry call returned a fresh map, wanted the same instance")
	}
}

// A set that creates or updates a frontend must deliver every map file the
// configuration loads for it, including the empty placeholders no route
// touched. A frontend re-created after an earlier set removed it cannot rely on
// its files still being on disk, and the commit refuses a missing pattern file.
func TestMapDiffsCoverEveryFileOfACreatedFrontend(t *testing.T) {
	mgr := newTestHaproxyConfMgr(t)
	mgr.params.StoreMapsOnDisk = true
	const frontendName = "hug_http_8080"
	mgr.configuration.diffs.Created.Frontends[frontendName] = testFrontend(frontendName)

	mapDiffs := mgr.firstSync.routeManager.buildMapDiffs()

	names := make([]string, 0, len(mapDiffs))
	for key, fileDiff := range mapDiffs {
		require.Equal(t, frontendName, key.Frontend,
			"every diff belongs to the frontend the set declares")
		require.Empty(t, fileDiff.Entries, "an untouched placeholder carries no entries")
		names = append(names, key.File)
	}
	expected := make([]string, 0, len(storage.MapFilesTypes))
	for _, mapType := range storage.MapFilesTypes {
		expected = append(expected, mapType+".map")
	}
	require.ElementsMatch(t, expected, names,
		"every map file the configuration references is delivered for a created frontend")

	mgr.params.StoreMapsOnDisk = false
	require.Empty(t, mgr.firstSync.routeManager.buildMapDiffs(),
		"a runtime-only deployment gets no placeholder delivery")
}

// The conversion describes only what changed: an entry with no pending intent
// is absent, and the operation comes from the state before the cycle.
func TestBuildMapFileDiffReportsChangedKeysOnly(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	state := maps.NewMapFileState("/maps", "path_exact.map", logger)
	one := int32(1)
	state.Entries[maps.EntryKey{Hostname: "a.example", Path: "/"}] = &maps.EntryValue{
		DesiredValue: map[string]*maps.WeightedValue{"be-new": {ValueName: "be-new", Weight: &one}},
		DiffValue: map[string]*maps.IntentValue{
			"be-new": {WeightedValue: maps.WeightedValue{ValueName: "be-new", Weight: &one}, Operation: maps.Create},
		},
	}
	state.Entries[maps.EntryKey{Hostname: "b.example", Path: "/"}] = &maps.EntryValue{
		CurrentValue: map[string]*maps.WeightedValue{"be-old": {ValueName: "be-old", Weight: &one}},
		DesiredValue: map[string]*maps.WeightedValue{"be-new": {ValueName: "be-new", Weight: &one}},
		DiffValue: map[string]*maps.IntentValue{
			"be-new": {WeightedValue: maps.WeightedValue{ValueName: "be-new", Weight: &one}, Operation: maps.Update},
		},
	}
	state.Entries[maps.EntryKey{Hostname: "c.example", Path: "/"}] = &maps.EntryValue{
		CurrentValue: map[string]*maps.WeightedValue{"be-old": {ValueName: "be-old", Weight: &one}},
		DiffValue: map[string]*maps.IntentValue{
			"be-old": {WeightedValue: maps.WeightedValue{ValueName: "be-old", Weight: &one}, Operation: maps.Delete},
		},
	}
	state.Entries[maps.EntryKey{Hostname: "unchanged.example", Path: "/"}] = &maps.EntryValue{
		CurrentValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
		DesiredValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
	}
	state.Entries[maps.EntryKey{Hostname: "bad key", Path: "/"}] = &maps.EntryValue{
		DesiredValue: map[string]*maps.WeightedValue{"be": {ValueName: "be", Weight: &one}},
		DiffValue: map[string]*maps.IntentValue{
			"be": {WeightedValue: maps.WeightedValue{ValueName: "be", Weight: &one}, Operation: maps.Create},
		},
	}

	fileDiff := buildMapFileDiff(state, logger)

	require.Equal(t, []diffs.MapEntryDiff{
		{Key: "a.example/", Op: diffs.MapCreate, Value: "be-new"},
		{Key: "b.example/", Op: diffs.MapUpdate, Value: "be-new"},
		{Key: "c.example/", Op: diffs.MapDelete, Value: ""},
	}, fileDiff.Entries, "only changed, safe keys are reported, sorted by key")
}

// A missing map file must be sent to the applier so it can create the empty
// placeholder the configuration references -- unless maps are not stored on
// disk at all, in which case only changes are delivered.
func TestMapFileNeedsDeliveryHonoursStoreMapsOnDisk(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	state := maps.NewMapFileState(t.TempDir(), "missing.map", logger)

	require.True(t, mapFileNeedsDelivery(state, true, slog.New(slog.DiscardHandler)), "the file is absent and the configuration references it")
	require.False(t, mapFileNeedsDelivery(state, false, slog.New(slog.DiscardHandler)), "no file is written in runtime-only mode")
}

// A route can be processed in a cycle where its listener is not programmed yet:
// the listener has no VirtualListenerName and the map fill skips it. When the
// listener is programmed later the route itself is unchanged, so the maps must
// still be filled -- otherwise the entries never appear.
func TestUnchangedHTTPRouteFillsListenerRouteMaps(t *testing.T) {
	mgr := newTestHaproxyConfMgr(t)
	mgr.controllerStore.GateTree = tree.NewGateTree()
	mgr.params.mapsStorage = storage.NewMapsStorage(mgr.logger, t.TempDir(), storage.StructureTypeMapsDefault)
	key := k8stypes.NamespacedName{Namespace: "tenant", Name: "route"}
	listener := &tree.Listener{
		K8sResource:         gatewayv1.Listener{Name: "http_8080", Protocol: gatewayv1.HTTPProtocolType},
		VirtualListenerName: "http_8080",
		AttachedRoutes:      tree.AttachedRoutes{key: {}},
	}
	route := tree.NewRoute(&gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
		Spec:       gatewayv1.HTTPRouteSpec{Hostnames: []gatewayv1.Hostname{"example.com"}},
	}, "controller")
	route.Valid = true
	route.TreeStatus = tree.TreeUpdate[tree.HTTPRoute]{Status: store.StatusUnchanged}
	route.Listeners.Set(gatewayv1.ParentReference{Name: "gw"}, []*tree.Listener{listener})

	(&RouteMgrImpl{topManager: mgr}).applyHTTPRouteListenerMaps(
		key, route, listener, map[maps.EntryKey]map[string]*maps.WeightedValue{})

	exact := mgr.params.mapsStorage.GetListenerRouteExactMatchMapFile(mgr.getFrontendName("http_8080"))
	require.NotEmpty(t, exact.Entries,
		"an unchanged route must fill its listener-route map once its listener is programmed")
}
