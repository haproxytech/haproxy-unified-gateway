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

package httproutematchconditions

import (
	"net/http"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"

	"github.com/stretchr/testify/suite"
)

type MatchConditionsSuite struct {
	base.BaseSuite
	client *httpclient.Client
}

func TestMatchConditionsSuite(t *testing.T) {
	suite.Run(t, new(MatchConditionsSuite))
}

func (s *MatchConditionsSuite) SetupSuite() {
	s.BaseSuite.SetupSuite("", 0)
	s.StartLocalBackend(httpclient.LocalBackendOpts{
		ServiceName: "http-echo",
		PortNames:   []string{"http", "https"},
		Handler:     httpclient.Echo("http-echo"),
	})
	s.client = s.NewHTTPClient(31081)
}

func (s *MatchConditionsSuite) TearDownSuite() {
	s.BaseSuite.TearDownSuite()
}

func (s *MatchConditionsSuite) expectEcho(host, path, method, query string, headers http.Header, wantStatus int) {
	reqPath := path
	if query != "" {
		reqPath += "?" + query
	}
	req := httpclient.Request{Method: method, Host: host, Path: reqPath, Header: headers}
	want := httpclient.Expectation{Status: wantStatus}
	if wantStatus == http.StatusOK {
		want.Check = func(r httpclient.Response) bool {
			var got httpclient.EchoResponse
			return r.JSON(&got) == nil &&
				got.Backend == "http-echo" &&
				got.Host == host &&
				got.Path == path &&
				(method == "" || got.Method == method) &&
				(query == "" || got.Query == query)
		}
	}
	s.ExpectHTTP(s.client, req, want)
}
