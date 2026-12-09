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

package base

import (
	"context"
	"fmt"
	"net/http"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
)

// StartLocalBackend starts an in-process HTTP backend and publishes its
// EndpointSlice for the suite's namespace.
func (b *BaseSuite) StartLocalBackend(opts httpclient.LocalBackendOpts) *httpclient.LocalBackend {
	return b.StartLocalBackendInNamespace(b.IntTest().Namespace, opts)
}

// StartLocalBackendInNamespace is StartLocalBackend for one of the suite's
// extra namespaces, so a suite serving several namespaces can give each its
// own backend.
func (b *BaseSuite) StartLocalBackendInNamespace(namespace string, opts httpclient.LocalBackendOpts) *httpclient.LocalBackend {
	backend := httpclient.NewLocalBackend(httpclient.Env{
		Ctx:       b.IntTest().Ctx,
		Client:    b.IntTest().Client,
		Namespace: namespace,
	}, opts)
	b.Require().NoError(backend.Start(b.IntTest().Ctx))
	b.T().Cleanup(func() {
		_ = backend.Cleanup(context.Background())
	})
	return backend
}

// NewHTTPClient reaches the suite's HAProxy at 127.0.0.1 on the template
// port's remapped value. Set Request.Host to address a virtual host.
func (b *BaseSuite) NewHTTPClient(templatePort int, opts ...httpclient.ClientOption) *httpclient.Client {
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", b.IntTest().PortMap[templatePort])
	return httpclient.NewClient(baseURL, opts...)
}

// NewHTTPSClient reaches the suite's HAProxy over HTTPS and accepts the test
// certificate. serverName is used for SNI, so HAProxy selects the listener's
// certificate by virtual host.
func (b *BaseSuite) NewHTTPSClient(templatePort int, serverName string, opts ...httpclient.ClientOption) *httpclient.Client {
	baseURL := fmt.Sprintf("https://127.0.0.1:%d", b.IntTest().PortMap[templatePort])
	opts = append([]httpclient.ClientOption{httpclient.WithInsecureTLS(serverName)}, opts...)
	return httpclient.NewClient(baseURL, opts...)
}

// ExpectHTTPEcho makes one GET and, for a 200, asserts it reached the named
// echo backend with the given Host and path. For a non-200 it asserts only the
// status, which is how a refusal or a non-matching route is checked.
func (b *BaseSuite) ExpectHTTPEcho(templatePort int, backend, host, path string, wantStatus int) {
	client := b.NewHTTPClient(templatePort)
	want := httpclient.Expectation{Status: wantStatus}
	if wantStatus == http.StatusOK {
		want.Check = func(r httpclient.Response) bool {
			var got httpclient.EchoResponse
			return r.JSON(&got) == nil &&
				got.Backend == backend &&
				got.Host == host &&
				got.Path == path
		}
	}
	b.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: host, Path: path}, want)
}

// ExpectHTTPSEcho is ExpectHTTPEcho over TLS, with serverName used for SNI.
func (b *BaseSuite) ExpectHTTPSEcho(templatePort int, backend, serverName, host, path string, wantStatus int) {
	client := b.NewHTTPSClient(templatePort, serverName)
	want := httpclient.Expectation{Status: wantStatus}
	if wantStatus == http.StatusOK {
		want.Check = func(r httpclient.Response) bool {
			var got httpclient.EchoResponse
			return r.JSON(&got) == nil &&
				got.Backend == backend &&
				got.Host == host &&
				got.Path == path
		}
	}
	b.ExpectHTTP(client, httpclient.Request{Method: http.MethodGet, Host: host, Path: path}, want)
}

// ExpectHTTP retries the request until it matches want, then fails with the
// last response's diff.
func (b *BaseSuite) ExpectHTTP(client *httpclient.Client, req httpclient.Request, want httpclient.Expectation) {
	b.RecordRequest()
	var got httpclient.Response
	matched := b.Eventually(func() bool {
		got = client.Do(req)
		return got.Matches(want)
	}, timeout, interval)
	if !matched {
		b.T().Fatalf("unexpected HTTP response for %s %s%s: %s", req.Method, req.Host, req.Path, got.Diff(want))
	}
}
