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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEcho(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://blue.haproxy/p?q=1", strings.NewReader("hello"))
	req.Header.Set("X-Test", "v")
	rec := httptest.NewRecorder()

	Echo("blue").ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type: got %q, want application/json", ct)
	}

	var got EchoResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode echo response: %v", err)
	}
	if got.Backend != "blue" {
		t.Errorf("backend: got %q, want blue", got.Backend)
	}
	if got.Method != http.MethodPost {
		t.Errorf("method: got %q, want POST", got.Method)
	}
	if got.Host != "blue.haproxy" {
		t.Errorf("host: got %q, want blue.haproxy", got.Host)
	}
	if got.Path != "/p" {
		t.Errorf("path: got %q, want /p", got.Path)
	}
	if got.Query != "q=1" {
		t.Errorf("query: got %q, want q=1", got.Query)
	}
	if headers := got.Headers["X-Test"]; len(headers) != 1 || headers[0] != "v" {
		t.Errorf("X-Test header: got %v, want [v]", headers)
	}
	if got.Body != "hello" {
		t.Errorf("body: got %q, want hello", got.Body)
	}
}

func TestStatic(t *testing.T) {
	rec := httptest.NewRecorder()

	Static(http.StatusTeapot, http.Header{"X-Static": []string{"yes"}}, "static").
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusTeapot {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusTeapot)
	}
	if header := rec.Header().Get("X-Static"); header != "yes" {
		t.Fatalf("X-Static: got %q, want yes", header)
	}
	if body := rec.Body.String(); body != "static" {
		t.Fatalf("body: got %q, want static", body)
	}
}

func TestRedirect(t *testing.T) {
	rec := httptest.NewRecorder()

	Redirect("https://example.com/").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusFound {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusFound)
	}
	if location := rec.Header().Get("Location"); location != "https://example.com/" {
		t.Fatalf("location: got %q, want https://example.com/", location)
	}
}

func TestDelay(t *testing.T) {
	rec := httptest.NewRecorder()
	start := time.Now()

	Delay(20*time.Millisecond, Static(http.StatusOK, nil, "late")).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Fatalf("elapsed: got %v, want at least 20ms", elapsed)
	}
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(body) != "late" {
		t.Fatalf("body: got %q, want late", body)
	}
}
