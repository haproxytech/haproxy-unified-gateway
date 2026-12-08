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

package httpclient

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientGetSetsHostAndHeaders(t *testing.T) {
	var gotHost, gotHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotHeader = r.Header.Get("X-Test")
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	resp := NewClient(server.URL).Get("blue.haproxy", "/p", map[string]string{"X-Test": "v"})

	if resp.Err != nil {
		t.Fatalf("request: %v", resp.Err)
	}
	if gotHost != "blue.haproxy" {
		t.Errorf("host: got %q, want blue.haproxy", gotHost)
	}
	if gotHeader != "v" {
		t.Errorf("X-Test: got %q, want v", gotHeader)
	}
	if resp.Status != http.StatusOK {
		t.Errorf("status: got %d, want %d", resp.Status, http.StatusOK)
	}
	if string(resp.Body) != "ok" {
		t.Errorf("body: got %q, want ok", resp.Body)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/next")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	resp := NewClient(server.URL).Get("blue.haproxy", "/", nil)

	if resp.Err != nil {
		t.Fatalf("request: %v", resp.Err)
	}
	if resp.Status != http.StatusFound {
		t.Errorf("status: got %d, want %d", resp.Status, http.StatusFound)
	}
	if location := resp.Header.Get("Location"); location != "/next" {
		t.Errorf("location: got %q, want /next", location)
	}
}

func TestResponseMatches(t *testing.T) {
	resp := Response{
		Status: http.StatusOK,
		Header: http.Header{"X-Test": []string{"v"}},
		Body:   []byte("hello world"),
	}

	if !resp.Matches(Expectation{Status: http.StatusOK, Header: map[string]string{"X-Test": "v"}, Body: "hello world"}) {
		t.Error("exact status/header/body should match")
	}
	if !resp.Matches(Expectation{Status: http.StatusOK, BodyContains: "world"}) {
		t.Error("body containment should match")
	}
	checked := false
	if !resp.Matches(Expectation{Status: http.StatusOK, Check: func(Response) bool {
		checked = true
		return true
	}}) {
		t.Error("a passing Check should match")
	}
	if !checked {
		t.Error("Check was not called")
	}
	if resp.Matches(Expectation{Status: http.StatusCreated}) {
		t.Error("a different status must not match")
	}
	if resp.Matches(Expectation{Status: http.StatusOK, Body: "other"}) {
		t.Error("a different body must not match")
	}
}

func TestResponseJSON(t *testing.T) {
	resp := Response{Body: []byte(`{"backend":"blue"}`)}

	var echo EchoResponse
	if err := resp.JSON(&echo); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if echo.Backend != "blue" {
		t.Errorf("backend: got %q, want blue", echo.Backend)
	}
}

func TestClientInsecureTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secure"))
	}))
	defer server.Close()

	resp := NewClient(server.URL, WithInsecureTLS("example.com")).Get("example.com", "/", nil)

	if resp.Err != nil {
		t.Fatalf("request: %v", resp.Err)
	}
	if resp.Status != http.StatusOK {
		t.Errorf("status: got %d, want %d", resp.Status, http.StatusOK)
	}
}

func TestClientTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secure"))
	}))
	defer server.Close()

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())

	resp := NewClient(server.URL, WithTLS("example.com", roots)).Get("example.com", "/", nil)

	if resp.Err != nil {
		t.Fatalf("request: %v", resp.Err)
	}
	if resp.Status != http.StatusOK {
		t.Errorf("status: got %d, want %d", resp.Status, http.StatusOK)
	}
	if string(resp.Body) != "secure" {
		t.Errorf("body: got %q, want secure", resp.Body)
	}
}
