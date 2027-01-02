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
package filters

import (
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// ---------------------------------------------------------------------------
// originToPattern
// ---------------------------------------------------------------------------

func TestOriginToPattern(t *testing.T) {
	tests := []struct {
		origin  string
		pattern string
	}{
		{"https://example.com", `https://example\.com`},
		{"https://*.example.com", `https://.*\.example\.com`},
		{"*", `.*`},
		{"http://foo.bar.baz", `http://foo\.bar\.baz`},
		{"https://example.com:8080", `https://example\.com:8080`},
	}
	for _, tc := range tests {
		t.Run(tc.origin, func(t *testing.T) {
			assert.Equal(t, tc.pattern, originToPattern(tc.origin))
		})
	}
}

// ---------------------------------------------------------------------------
// buildCORSOriginConfig
// ---------------------------------------------------------------------------

func TestBuildCORSOriginConfig(t *testing.T) {
	tests := []struct {
		name             string
		origins          []gatewayv1.CORSOrigin
		allowCredentials bool
		wantHeader       string
		wantCondEmpty    bool // true when condTest should be ""
	}{
		{
			name:          "no origins → wildcard, no credentials",
			origins:       nil,
			wantHeader:    "*",
			wantCondEmpty: true,
		},
		{
			name:          "explicit wildcard, no credentials",
			origins:       []gatewayv1.CORSOrigin{"*"},
			wantHeader:    "*",
			wantCondEmpty: true,
		},
		{
			name:             "wildcard with credentials → echo origin",
			origins:          []gatewayv1.CORSOrigin{"*"},
			allowCredentials: true,
			wantHeader:       "%[req.hdr(Origin)]",
			wantCondEmpty:    false,
		},
		{
			name:          "specific origin",
			origins:       []gatewayv1.CORSOrigin{"https://example.com"},
			wantHeader:    "%[req.hdr(Origin)]",
			wantCondEmpty: false,
		},
		{
			name:          "multiple specific origins",
			origins:       []gatewayv1.CORSOrigin{"https://a.com", "https://b.com"},
			wantHeader:    "%[req.hdr(Origin)]",
			wantCondEmpty: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := buildCORSOriginConfig(tc.origins, tc.allowCredentials)
			assert.Equal(t, tc.wantHeader, cfg.headerValue)
			if tc.wantCondEmpty {
				assert.Empty(t, cfg.condTest)
			} else {
				assert.NotEmpty(t, cfg.condTest)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// quoteFmt
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// corsPreflightHeaders
// ---------------------------------------------------------------------------

func TestCORSPreflightHeaders(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }

	tests := []struct {
		name       string
		filter     *gatewayv1.HTTPCORSFilter
		want       map[string]string
		wantReject bool
	}{
		{
			name: "expose headers are returned on preflight",
			filter: &gatewayv1.HTTPCORSFilter{
				AllowOrigins:     []gatewayv1.CORSOrigin{"https://www.foo.com"},
				AllowMethods:     []gatewayv1.HTTPMethodWithWildcard{"GET"},
				AllowHeaders:     []gatewayv1.HTTPHeaderName{"x-header-1"},
				ExposeHeaders:    []gatewayv1.HTTPHeaderName{"x-header-3", "x-header-4"},
				AllowCredentials: boolPtr(true),
			},
			want: map[string]string{
				"Access-Control-Allow-Methods":  "GET",
				"Access-Control-Allow-Headers":  "x-header-1",
				"Access-Control-Expose-Headers": `"x-header-3, x-header-4"`,
			},
			wantReject: true,
		},
		{
			name: "credentialed wildcards echo the request",
			filter: &gatewayv1.HTTPCORSFilter{
				AllowOrigins:     []gatewayv1.CORSOrigin{"*"},
				AllowMethods:     []gatewayv1.HTTPMethodWithWildcard{"*"},
				AllowHeaders:     []gatewayv1.HTTPHeaderName{"*"},
				AllowCredentials: boolPtr(true),
			},
			want: map[string]string{
				"Access-Control-Allow-Methods": "%[req.hdr(access-control-request-method)]",
				"Access-Control-Allow-Headers": "%[req.fhdr(access-control-request-headers)]",
			},
		},
		{
			name: "wildcards without credentials stay literal",
			filter: &gatewayv1.HTTPCORSFilter{
				AllowOrigins: []gatewayv1.CORSOrigin{"*"},
				AllowMethods: []gatewayv1.HTTPMethodWithWildcard{"*"},
				AllowHeaders: []gatewayv1.HTTPHeaderName{"*"},
			},
			want: map[string]string{
				"Access-Control-Allow-Methods": "*",
				"Access-Control-Allow-Headers": "*",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reqRules, _ := corsRules(tc.filter)
			var preflight *models.HTTPRequestRule
			var rejected bool
			for _, rule := range reqRules {
				if rule.Type != "return" {
					continue
				}
				if rule.ReturnStatusCode != nil && *rule.ReturnStatusCode == 403 {
					rejected = true
					continue
				}
				if preflight == nil {
					preflight = rule
				}
			}
			require.NotNil(t, preflight)
			assert.Equal(t, tc.wantReject, rejected)

			got := make(map[string]string, len(preflight.ReturnHeaders))
			for _, h := range preflight.ReturnHeaders {
				got[*h.Name] = *h.Fmt
			}
			for name, value := range tc.want {
				assert.Equal(t, value, got[name], name)
			}
		})
	}
}

func TestQuoteFmt(t *testing.T) {
	assert.Equal(t, "GET", quoteFmt("GET"))
	assert.Equal(t, `"GET, POST"`, quoteFmt("GET, POST"))
	assert.Equal(t, `"a b"`, quoteFmt("a b"))
	assert.Equal(t, "nospace", quoteFmt("nospace"))
}

// ---------------------------------------------------------------------------
// regexEscapePath
// ---------------------------------------------------------------------------

func TestRegexEscapePath(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"/api/v1", `/api/v1`},
		{"/api.v1", `/api\.v1`},
		{"/api+v1", `/api\+v1`},
		{"/foo/bar", `/foo/bar`},
	}
	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			assert.Equal(t, tc.expected, regexEscapePath(tc.input))
		})
	}
}

// ---------------------------------------------------------------------------
// requestRedirectRules
// ---------------------------------------------------------------------------

func TestRequestRedirectRules(t *testing.T) {
	tests := []struct {
		name        string
		filter      gatewayv1.HTTPRequestRedirectFilter
		matchPrefix string
		wantLen     int
		wantValue   string // RedirValue of the first rule
		wantType    string // RedirType
	}{
		{
			name: "scheme-only redirect",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Scheme: new("https"),
			},
			wantLen:   1,
			wantType:  "scheme",
			wantValue: "https",
		},
		{
			name: "hostname redirect keeps the request scheme",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Hostname: (*gatewayv1.PreciseHostname)(new("new.example.com")),
			},
			wantLen:   1,
			wantType:  "location",
			wantValue: "%[ssl_fc,iif(https,http)]://new.example.com:%[dst_port]%[path]",
		},
		{
			name: "port-only redirect keeps the request scheme and host",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Port: new(gatewayv1.PortNumber(8083)),
			},
			wantLen:   1,
			wantType:  "location",
			wantValue: "%[ssl_fc,iif(https,http)]://%[req.hdr(host),host_only]:8083%[path]",
		},
		{
			name: "explicit scheme and path replacement",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Scheme: new("https"),
				Path: &gatewayv1.HTTPPathModifier{
					Type:            gatewayv1.FullPathHTTPPathModifier,
					ReplaceFullPath: new("/new-path"),
				},
			},
			wantLen:   1,
			wantType:  "location",
			wantValue: "https://%[req.hdr(host),host_only]/new-path",
		},
		{
			name: "full path replacement",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:            gatewayv1.FullPathHTTPPathModifier,
					ReplaceFullPath: new("/new-path"),
				},
			},
			wantLen:   1,
			wantType:  "location",
			wantValue: "/new-path",
		},
		{
			name: "prefix match on root",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/new"),
				},
			},
			matchPrefix: "/",
			wantLen:     1,
			wantType:    "location",
		},
		{
			name: "prefix match on non-root",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/new"),
				},
			},
			matchPrefix: "/old",
			wantLen:     1,
			wantType:    "location",
			wantValue:   "%[path,regsub(^/old,/new)]",
		},
		{
			// replacePrefixMatch "/" with root matchPrefix keeps the path unchanged.
			name: "replace root prefix with root preserves path",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/"),
				},
			},
			matchPrefix: "/",
			wantLen:     1,
			wantType:    "location",
			wantValue:   "%[path]",
		},
		{
			name: "custom status code",
			filter: gatewayv1.HTTPRequestRedirectFilter{
				Scheme:     new("https"),
				StatusCode: new(301),
			},
			wantLen:  1,
			wantType: "scheme",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rules := requestRedirectRules(&tc.filter, tc.matchPrefix)
			require.Len(t, rules, tc.wantLen)
			assert.Equal(t, tc.wantType, rules[0].RedirType)
			if tc.wantValue != "" {
				assert.Equal(t, tc.wantValue, rules[0].RedirValue)
			}
		})
	}
}

// The redirect status code is the only thing a status-only redirect decides, and
// 303/307/308 are gated behind their own conformance features. Every rule of a
// redirect filter must carry the requested code, defaulting to 302.
func TestRequestRedirectRules_CarryTheStatusCode(t *testing.T) {
	filters := []struct {
		name   string
		filter func(code *int) gatewayv1.HTTPRequestRedirectFilter
	}{
		{name: "status only", filter: func(code *int) gatewayv1.HTTPRequestRedirectFilter {
			return gatewayv1.HTTPRequestRedirectFilter{StatusCode: code}
		}},
		{name: "with scheme", filter: func(code *int) gatewayv1.HTTPRequestRedirectFilter {
			return gatewayv1.HTTPRequestRedirectFilter{Scheme: new("https"), StatusCode: code}
		}},
		{name: "with a full path", filter: func(code *int) gatewayv1.HTTPRequestRedirectFilter {
			return gatewayv1.HTTPRequestRedirectFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:            gatewayv1.FullPathHTTPPathModifier,
					ReplaceFullPath: new("/elsewhere"),
				},
				StatusCode: code,
			}
		}},
	}

	codes := []struct {
		name string
		code *int
		want int64
	}{
		{name: "default", want: 302},
		{name: "301", code: new(301), want: 301},
		{name: "303", code: new(303), want: 303},
		{name: "307", code: new(307), want: 307},
		{name: "308", code: new(308), want: 308},
	}

	for _, shape := range filters {
		for _, c := range codes {
			t.Run(shape.name+"/"+c.name, func(t *testing.T) {
				filter := shape.filter(c.code)
				rules := requestRedirectRules(&filter, "/")
				require.NotEmpty(t, rules)
				for i, rule := range rules {
					require.NotNil(t, rule.RedirCode, "rule %d must set the redirect code", i)
					assert.Equal(t, c.want, *rule.RedirCode, "rule %d", i)
				}
			})
		}
	}
}

// ---------------------------------------------------------------------------
// urlRewriteRules
// ---------------------------------------------------------------------------

func TestURLRewriteRules(t *testing.T) {
	tests := []struct {
		name        string
		filter      gatewayv1.HTTPURLRewriteFilter
		matchPrefix string
		wantLen     int
		wantType    string // Type of first rule
	}{
		{
			name: "hostname rewrite",
			filter: gatewayv1.HTTPURLRewriteFilter{
				Hostname: (*gatewayv1.PreciseHostname)(new("new.example.com")),
			},
			wantLen:  1,
			wantType: "set-header",
		},
		{
			name: "full path replacement",
			filter: gatewayv1.HTTPURLRewriteFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:            gatewayv1.FullPathHTTPPathModifier,
					ReplaceFullPath: new("/new"),
				},
			},
			wantLen:  1,
			wantType: "set-path",
		},
		{
			name: "prefix match on root",
			filter: gatewayv1.HTTPURLRewriteFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/new"),
				},
			},
			matchPrefix: "/",
			wantLen:     1,
			wantType:    "set-path",
		},
		{
			name: "prefix match on non-root",
			filter: gatewayv1.HTTPURLRewriteFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/new"),
				},
			},
			matchPrefix: "/old",
			wantLen:     1,
			wantType:    "replace-path",
		},
		{
			// replacePrefixMatch "/" on a non-root prefix needs two rules:
			// one for the exact prefix (→ "/") and one for prefix+suffix.
			name: "strip prefix to root",
			filter: gatewayv1.HTTPURLRewriteFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/"),
				},
			},
			matchPrefix: "/strip-prefix",
			wantLen:     2,
			wantType:    "replace-path",
		},
		{
			// replacePrefixMatch "/" with root matchPrefix is a no-op: every path
			// maps to itself, so no rewrite rule should be emitted.
			name: "replace root prefix with root is no-op",
			filter: gatewayv1.HTTPURLRewriteFilter{
				Path: &gatewayv1.HTTPPathModifier{
					Type:               gatewayv1.PrefixMatchHTTPPathModifier,
					ReplacePrefixMatch: new("/"),
				},
			},
			matchPrefix: "/",
			wantLen:     0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rules := urlRewriteRules(&tc.filter, tc.matchPrefix)
			require.Len(t, rules, tc.wantLen)
			if len(rules) > 0 {
				assert.Equal(t, tc.wantType, rules[0].Type)
			}
		})
	}
}

// The Gateway API ignores a trailing "/" of the matched prefix, so "/foo/" must
// give the same rules as "/foo".
func TestReplacePrefixMatchIgnoresTrailingSlash(t *testing.T) {
	tests := []struct {
		name         string
		matchPrefix  string
		replacement  string
		wantRewrite  [][2]string // path regex and replacement of each rule
		wantRedirect string
	}{
		{"no trailing slash", "/foo", "/xyz", [][2]string{{"^/foo(/.*)?$", "/xyz\\1"}}, "%[path,regsub(^/foo,/xyz)]"},
		{"trailing slash", "/foo/", "/xyz", [][2]string{{"^/foo(/.*)?$", "/xyz\\1"}}, "%[path,regsub(^/foo,/xyz)]"},
		{"trailing slash on both", "/foo/", "/xyz/", [][2]string{{"^/foo(/.*)?$", "/xyz\\1"}}, "%[path,regsub(^/foo,/xyz)]"},
		{"two segments", "/foo/bar/", "/xyz", [][2]string{{"^/foo/bar(/.*)?$", "/xyz\\1"}}, "%[path,regsub(^/foo/bar,/xyz)]"},
		{"shortest prefix", "/f/", "/xyz", [][2]string{{"^/f(/.*)?$", "/xyz\\1"}}, "%[path,regsub(^/f,/xyz)]"},
		{"strip the prefix", "/foo", "/", [][2]string{{"^/foo$", "/"}, {"^/foo(/.*)?$", "\\1"}}, "%[path,regsub(^/foo/?,/)]"},
		{"strip the prefix with a trailing slash", "/foo/", "/", [][2]string{{"^/foo$", "/"}, {"^/foo(/.*)?$", "\\1"}}, "%[path,regsub(^/foo/?,/)]"},
		{"empty replacement", "/foo/", "", [][2]string{{"^/foo$", "/"}, {"^/foo(/.*)?$", "\\1"}}, "%[path,regsub(^/foo/?,/)]"},
		{"root prefix", "/", "/", nil, "%[path]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotRewrite [][2]string
			for _, rule := range ToHAProxyRules(rewriteFilter(prefixPath(tc.replacement)), tc.matchPrefix).HTTPRequestRules {
				gotRewrite = append(gotRewrite, [2]string{rule.PathMatch, rule.PathFmt})
			}
			assert.Equal(t, tc.wantRewrite, gotRewrite)

			path := prefixPath(tc.replacement)
			redirect := ToHAProxyRules(redirectFilter(gatewayv1.HTTPRequestRedirectFilter{Path: &path}), tc.matchPrefix)
			require.Len(t, redirect.RedirectRules, 1)
			assert.Equal(t, tc.wantRedirect, redirect.RedirectRules[0].RedirValue)
		})
	}
}

// ---------------------------------------------------------------------------
// ToHAProxyRules — integration of filter pipeline
// ---------------------------------------------------------------------------

func TestToHAProxyRules(t *testing.T) {
	t.Run("request header modifier", func(t *testing.T) {
		result := ToHAProxyRules([]gatewayv1.HTTPRouteFilter{
			{
				Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Set:    []gatewayv1.HTTPHeader{{Name: "X-Foo", Value: "bar"}},
					Add:    []gatewayv1.HTTPHeader{{Name: "X-Added", Value: "yes"}},
					Remove: []string{"X-Remove"},
				},
			},
		}, "")
		// 1 set-header + 2 rules per add (conditional set + fallback add) + 1 del-header
		assert.Len(t, result.HTTPRequestRules, 4)
		assert.Empty(t, result.HTTPResponseRules)
		assert.False(t, result.IsRedirect)
	})

	t.Run("add header appends to existing value", func(t *testing.T) {
		result := ToHAProxyRules([]gatewayv1.HTTPRouteFilter{
			{
				Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Add: []gatewayv1.HTTPHeader{{Name: "X-Append", Value: "new-val"}},
				},
			},
		}, "")
		require.Len(t, result.HTTPRequestRules, 2)
		// Rule 0: conditional set-header combining existing + new value
		r0 := result.HTTPRequestRules[0]
		assert.Equal(t, "set-header", r0.Type)
		assert.Equal(t, "X-Append", r0.HdrName)
		assert.Equal(t, "%[req.fhdr(X-Append)],'new-val'", r0.HdrFormat)
		assert.Equal(t, "if", r0.Cond)
		assert.Equal(t, "{ hdr_cnt(X-Append) gt 0 }", r0.CondTest)
		// Rule 1: add-header when header is absent
		r1 := result.HTTPRequestRules[1]
		assert.Equal(t, "add-header", r1.Type)
		assert.Equal(t, "unless", r1.Cond)
	})

	t.Run("response header modifier", func(t *testing.T) {
		result := ToHAProxyRules([]gatewayv1.HTTPRouteFilter{
			{
				Type: gatewayv1.HTTPRouteFilterResponseHeaderModifier,
				ResponseHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Set: []gatewayv1.HTTPHeader{{Name: "X-Resp", Value: "ok"}},
				},
			},
		}, "")
		assert.Empty(t, result.HTTPRequestRules)
		assert.Len(t, result.HTTPResponseRules, 1)
	})

	t.Run("request redirect sets IsRedirect", func(t *testing.T) {
		result := ToHAProxyRules([]gatewayv1.HTTPRouteFilter{
			{
				Type: gatewayv1.HTTPRouteFilterRequestRedirect,
				RequestRedirect: &gatewayv1.HTTPRequestRedirectFilter{
					Scheme: new("https"),
				},
			},
		}, "")
		assert.True(t, result.IsRedirect)
		assert.NotEmpty(t, result.RedirectRules)
	})

	// Not yet implemented
	// t.Run("RequestMirror is silently ignored", func(t *testing.T) {
	// 	result := ToHAProxyRules([]gatewayv1.HTTPRouteFilter{
	// 		{Type: gatewayv1.HTTPRouteFilterRequestMirror},
	// 	}, "")
	// 	assert.Empty(t, result.HTTPRequestRules)
	// 	assert.Empty(t, result.HTTPResponseRules)
	// 	assert.False(t, result.IsRedirect)
	// })
}
