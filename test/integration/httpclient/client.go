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
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Request is one HTTP call. Host overrides the URL host, so a case can address
// a virtual host while connecting to the suite's HAProxy on 127.0.0.1.
type Request struct {
	Method string
	Host   string
	Path   string
	Header http.Header
	Body   []byte
}

// Response is the result of a call. Err is set instead of failing the test, so a
// caller can retry until the controller and HAProxy have converged.
type Response struct {
	Err    error
	Header http.Header
	Body   []byte
	Status int
}

// Expectation is what a response must look like. Empty Body and BodyContains
// are not checked; Check is the extension point for JSON or other assertions.
type Expectation struct {
	Header       map[string]string
	Check        func(Response) bool
	Body         string
	BodyContains string
	Status       int
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// Client sends HTTP requests to one base URL.
type Client struct {
	httpClient *http.Client
	baseURL    string
}

// NewClient returns a client that does not follow redirects, so redirect
// filters are asserted on the redirect response itself.
func NewClient(baseURL string, opts ...ClientOption) *Client {
	client := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	for _, opt := range opts {
		opt(client)
	}
	return client
}

// WithTimeout overrides the default 5s request timeout.
func WithTimeout(d time.Duration) ClientOption {
	return func(c *Client) {
		c.httpClient.Timeout = d
	}
}

// WithTLS makes the client validate the server certificate for serverName
// against roots. A nil roots uses the system pool.
func WithTLS(serverName string, roots *x509.CertPool) ClientOption {
	return func(c *Client) {
		c.httpClient.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				ServerName: serverName,
				RootCAs:    roots,
			},
		}
	}
}

// WithInsecureTLS accepts any server certificate, using serverName for SNI.
// The fixtures use self-signed certificates, so this is the TLS equivalent of
// the loopback address used for plain HTTP.
func WithInsecureTLS(serverName string) ClientOption {
	return func(c *Client) {
		c.httpClient.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				ServerName:         serverName,
				InsecureSkipVerify: true, // test-only client
			},
		}
	}
}

// Do performs one request and reads the whole body.
func (c *Client) Do(req Request) Response {
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}

	httpReq, err := http.NewRequest(method, c.baseURL+req.Path, bytes.NewReader(req.Body))
	if err != nil {
		return Response{Err: err}
	}
	if req.Host != "" {
		httpReq.Host = req.Host
	}
	for name, values := range req.Header {
		for _, value := range values {
			httpReq.Header.Add(name, value)
		}
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return Response{Err: err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return Response{Status: resp.StatusCode, Header: resp.Header, Err: err}
	}
	return Response{Status: resp.StatusCode, Header: resp.Header, Body: body}
}

// Get is the common host/path/header call.
func (c *Client) Get(host, path string, headers map[string]string) Response {
	header := make(http.Header, len(headers))
	for name, value := range headers {
		header.Set(name, value)
	}
	return c.Do(Request{Method: http.MethodGet, Host: host, Path: path, Header: header})
}

// Matches reports whether the response satisfies every field set in want.
func (r Response) Matches(want Expectation) bool {
	if r.Err != nil || r.Status != want.Status {
		return false
	}
	for name, value := range want.Header {
		if r.Header.Get(name) != value {
			return false
		}
	}
	if want.Body != "" && string(r.Body) != want.Body {
		return false
	}
	if want.BodyContains != "" && !strings.Contains(string(r.Body), want.BodyContains) {
		return false
	}
	return want.Check == nil || want.Check(r)
}

// Diff is a short comparison for failure messages.
func (r Response) Diff(want Expectation) string {
	if r.Err != nil {
		return fmt.Sprintf("request failed: %v", r.Err)
	}
	return fmt.Sprintf("status=%d headers=%v body=%q; want status=%d headers=%v body=%q contains=%q",
		r.Status, r.Header, r.Body, want.Status, want.Header, want.Body, want.BodyContains)
}

// JSON decodes the response body into v.
func (r Response) JSON(v any) error {
	return json.Unmarshal(r.Body, v)
}
