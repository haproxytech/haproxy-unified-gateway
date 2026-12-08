package haproxy

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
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
			wantKey:    maps.EntryKey{Hostname: "example.com", Path: "/foo/"},
		},
		{
			name:       "prefix-path wildcard-host uses prefix bucket",
			hostname:   "*.example.com",
			pathType:   gatewayv1.PathMatchPathPrefix,
			path:       "/foo",
			wantBucket: bucketPrefix,
			wantKey:    maps.EntryKey{Hostname: ".example.com", Path: "/foo/"},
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
			// root path "/" with prefix type and wildcard host → prefix bucket, root key
			name:       "prefix-path root wildcard-host",
			hostname:   "*.example.com",
			pathType:   gatewayv1.PathMatchPathPrefix,
			path:       "/",
			wantBucket: bucketPrefix,
			wantKey:    maps.EntryKey{Hostname: ".example.com", Path: "/"},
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

// TestResolveEntryPrefixElementBoundary: prefix keys are element-terminated, so
// the configured /v2 and /v2/ land on one key while a request path only matches
// at a path-element boundary (lookups append "/" on the native and Lua sides).
func TestResolveEntryPrefixElementBoundary(t *testing.T) {
	ptr := func(s gatewayv1.PathMatchType) *gatewayv1.PathMatchType { return &s }
	strPtr := func(s string) *string { return &s }

	for _, tc := range []struct{ in, want string }{
		{"/v2", "/v2/"},
		{"/v2/", "/v2/"},
		{"/", "/"},
		{"", "/"},
		{"/api/", "/api/"},
	} {
		d := newDesiredBackendsMaps()
		match := gatewayv1.HTTPRouteMatch{Path: &gatewayv1.HTTPPathMatch{
			Type:  ptr(gatewayv1.PathMatchPathPrefix),
			Value: strPtr(tc.in),
		}}
		_, key := d.resolveEntry("l1/r1", match)
		if key.Path != tc.want {
			t.Errorf("prefix %q → path key %q, want %q", tc.in, key.Path, tc.want)
		}
		if _, ok := d.prefix[key]; !ok {
			t.Errorf("prefix %q: key %+v missing from prefix bucket", tc.in, key)
		}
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

// The runtime CLI splits commands on ';' and consumes a lone '\' before other
// characters. Map keys and values must therefore escape both, or the stored
// entry is truncated at the first ';' — which is how conditional route
// values, being ';'-delimited candidate lists, first broke in conformance.
func TestEscapeForRuntime(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain key", "l1/r1/", "l1/r1/"},
		{"conditional value", "~1;h=version:e:one>be1;>be2", `~1\;h=version:e:one>be1\;>be2`},
		{"semicolon in path", "l1/r1/api;v1/", `l1/r1/api\;v1/`},
		{"json value", `{"a":"wr","l":"be1:1"}`, `{"a":"wr","l":"be1:1"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Values escape backslashes; keys keep the historical
			// backslash handling and only gain ';' escaping.
			if got := escapeValueForRuntime(tt.in); got != tt.want {
				t.Errorf("escapeValueForRuntime(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestEscapeValueForRuntimeBackslash(t *testing.T) {
	// A backslash must survive the CLI's own unescaping.
	if got := escapeValueForRuntime(`a\b;c`); got != `a\\b\;c` {
		t.Errorf("got %q, want %q", got, `a\\b\;c`)
	}
}

func TestEscapeSlashForRuntimeSemicolon(t *testing.T) {
	if got := escapeSlashForRuntime("l1/r1/a;b"); got != `l1/r1/a\;b` {
		t.Errorf("got %q, want %q", got, `l1/r1/a\;b`)
	}
}

// rawMapCommand must accept the empty and plain replies HAProxy sends for
// successful map edits, and turn the "[N]:"-prefixed replies its socket
// framing produces for errors -- 'entry not found.' among them, which the
// set-then-add fallback matches -- into errors carrying that text.
func TestRawMapCommand(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		execErr error
		wantErr string
	}{
		{name: "empty reply is success", out: ""},
		{name: "plain reply is success", out: "some data"},
		{name: "short reply is success", out: "[1]:"},
		{
			name:    "entry not found is an error",
			out:     "[1]: entry not found.\n",
			wantErr: "entry not found",
		},
		{
			name:    "any severity code is an error",
			out:     "[3]: No such backend.\n",
			wantErr: "No such backend",
		},
		{
			name:    "transport error is wrapped with the command",
			execErr: errors.New("connection refused"),
			wantErr: "connection refused",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := "set map #9 key value"
			exec := func(string) (string, error) { return tt.out, tt.execErr }
			err := rawMapCommand(exec, command)
			switch {
			case tt.wantErr == "":
				if err != nil {
					t.Errorf("rawMapCommand() = %q, want nil", err)
				}
			case err == nil:
				t.Errorf("rawMapCommand() = nil, want error containing %q", tt.wantErr)
			case !strings.Contains(err.Error(), tt.wantErr):
				t.Errorf("rawMapCommand() = %q, want error containing %q", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), command) {
				t.Errorf("rawMapCommand() = %q, want the command in the error", err)
			}
		})
	}
}

// One failing map entry must not stop the pass: the entries after it are
// still pushed, and every failure is reported. A return-on-error here is
// what turned a single poisoned entry into collateral 404s for the innocent
// routes sharing its batch.
func TestSyncMapFileAccumulatesErrors(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := &RouteMgrImpl{
		topManager: &HaproxyConfMgrImpl{logger: logger},
	}
	one := int32(1)
	entries := map[maps.EntryKey]*maps.EntryValue{}
	for _, hostname := range []string{"l1/a", "l1/b", "l1/c"} {
		entries[maps.EntryKey{Hostname: hostname}] = &maps.EntryValue{
			DesiredValue: map[string]*maps.WeightedValue{
				"be1": {ValueName: "be1", Weight: &one},
			},
		}
	}
	mapFile := maps.NewMapFileState(t.TempDir(), "listener_route_wildcard_match.map", logger)
	mapFile.Entries = entries

	var commands []string
	exec := func(command string) (string, error) {
		commands = append(commands, command)
		// Not "entry not found": the set→add fallback must not fire, so
		// each entry accounts for exactly one command.
		return "[2]: socket is broken", nil
	}

	err := mgr.syncMapFile(exec, "#9", mapFile)

	if err == nil {
		t.Fatal("syncMapFile() = nil, want the accumulated failures")
	}
	for _, hostname := range []string{"l1/a", "l1/b", "l1/c"} {
		if !strings.Contains(err.Error(), hostname) {
			t.Errorf("syncMapFile() error misses the %q entry: %q", hostname, err)
		}
	}
	if len(commands) != len(entries) {
		t.Errorf("executor ran %d commands, want %d: the entries after the first failure were never attempted: %v",
			len(commands), len(entries), commands)
	}
}
