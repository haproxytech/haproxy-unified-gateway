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

package shared

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/httpclient"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	templateHTTPPort  = 8080
	templateHTTPSPort = 8443
)

const (
	waitTimeout = 25 * time.Second
	waitTick    = 250 * time.Millisecond
)

// startEcho starts a local backend serving Service service in namespace and
// answering with label, which traffic assertions compare against.
func (s *SharedSuite) startEcho(namespace, service, label string) {
	s.StartLocalBackendInNamespace(namespace, httpclient.LocalBackendOpts{
		ServiceName:   service,
		Handler:       httpclient.Echo(label),
		CreateService: true,
	})
}

// startEndpointBackend publishes the EndpointSlice of Service service in
// namespace without creating the Service, which the fixtures provide. The
// returned backend can be stopped mid-test to remove its server.
func (s *SharedSuite) startEndpointBackend(namespace, service, label string) *httpclient.LocalBackend {
	return s.StartLocalBackendInNamespace(namespace, httpclient.LocalBackendOpts{
		ServiceName: service,
		Handler:     httpclient.Echo(label),
	})
}

// backendName is the backend HUG creates for a Service's port 80.
func backendName(namespace, service string) string {
	return fmt.Sprintf("hug_%s_%s_80__", namespace, service)
}

// dumpMapsEnv makes expectMaps rewrite the expectation files instead of
// comparing them, so a new state can be captured and reviewed.
const dumpMapsEnv = "HUG_DUMP_MAPS"

// expectMaps compares the whole file and runtime maps of one frontend against
// the expectation directory, using the existing ExpectMapContents helper.
func (s *SharedSuite) expectMaps(frontend, expectationsDir string) {
	if os.Getenv(dumpMapsEnv) != "" {
		s.WaitForNoReloadsAnyMore(30*time.Second, 2*time.Second)
		s.dumpMaps(frontend, expectationsDir)
		return
	}
	s.ExpectMapContents(frontend, expectationsDir)
}

// dumpMaps copies the frontend's maps into the expectation directory.
func (s *SharedSuite) dumpMaps(frontend, expectationsDir string) {
	mapsBase := filepath.Join(s.IntTest().HaproxyCfgDir, "maps")
	actualFrontend := utils.SubstitutePortsInString(frontend, s.IntTest().PortMap)
	dstDir := filepath.Join(expectationsDir, frontend)
	s.Require().NoError(os.MkdirAll(dstDir, 0o755))

	readDir := mapsBase
	source := mapsBase
	stripPrefix := ""
	if s.IntTest().MapStorageType != storage.StructureTypeMapsFlat {
		readDir = filepath.Join(mapsBase, actualFrontend)
		source = readDir
	} else {
		stripPrefix = actualFrontend + "_"
	}
	entries, err := os.ReadDir(readDir)
	if os.IsNotExist(err) {
		// No map was written for this frontend: every expectation stays empty.
		return
	}
	s.Require().NoError(err)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".map") {
			continue
		}
		if stripPrefix != "" {
			var ok bool
			name, ok = strings.CutPrefix(name, stripPrefix)
			if !ok {
				continue
			}
		}
		content, err := os.ReadFile(filepath.Join(source, entry.Name()))
		s.Require().NoError(err)
		s.Require().NoError(os.WriteFile(filepath.Join(dstDir, name), content, 0o644))
	}
}

// expectStableNoReload asserts the data plane reaches a window without reloads
// and then stays reload-free, which catches a reload loop after programming.
func (s *SharedSuite) expectStableNoReload() {
	pid := s.WaitForNoReloadsAnyMore(30*time.Second, 2*time.Second)
	s.ConsistentlyNoReload(pid, 2*time.Second)
}

// requestWithHeader builds a GET, with an optional header, to host and path.
func requestWithHeader(host, path, name, value string) httpclient.Request {
	req := httpclient.Request{Method: http.MethodGet, Host: host, Path: path}
	if name != "" {
		req.Header = http.Header{name: {value}}
	}
	return req
}

// echoExpectation matches a 200 that reached backend for host at path.
func echoExpectation(backend, host, path string) httpclient.Expectation {
	return httpclient.Expectation{Status: http.StatusOK, Check: func(r httpclient.Response) bool {
		var got httpclient.EchoResponse
		return r.JSON(&got) == nil &&
			got.Backend == backend &&
			got.Host == host &&
			got.Path == path
	}}
}

// fixtureApply is one fixture directory applied into one namespace.
type fixtureApply struct {
	Namespace string
	Path      string
	Names     []string
}

// applyFixtures applies every fixture concurrently and waits for them all. It
// is how a case deploys several Gateways and routes at once, so their
// reconciliation and runtime pushes overlap.
func (s *SharedSuite) applyFixtures(applies ...fixtureApply) {
	errs := make([]error, len(applies))
	var wg sync.WaitGroup
	for i := range applies {
		wg.Go(func() {
			apply := applies[i]
			errs[i] = utils.CreateRuntimeObjectsFromYAMLFiles(utils.RuntimeYamlParams{
				Ctx:               s.IntTest().Ctx,
				CrtlruntimeClient: s.IntTest().Client,
				Namespace:         apply.Namespace,
				Dir:               apply.Path,
				WaitForResult:     true,
				ManifestNames:     apply.Names,
				PortMap:           s.IntTest().PortMap,
			})
		})
	}
	wg.Wait()
	for _, err := range errs {
		s.Require().NoError(err)
	}
	for _, apply := range applies {
		s.MarkRoutingFixture(apply.Path, apply.Names)
	}
}

// trafficCase is one request and the backend it must reach.
type trafficCase struct {
	Port    int
	Host    string
	Path    string
	Backend string
}

// expectEchoConcurrently fires every request concurrently and waits for all
// of them, so traffic to several Gateways overlaps.
func (s *SharedSuite) expectEchoConcurrently(cases ...trafficCase) {
	errs := make([]error, len(cases))
	var wg sync.WaitGroup
	for i := range cases {
		wg.Go(func() {
			tc := cases[i]
			client := s.NewHTTPClient(tc.Port)
			want := httpclient.Expectation{Status: http.StatusOK, Check: func(r httpclient.Response) bool {
				var got httpclient.EchoResponse
				return r.JSON(&got) == nil &&
					got.Backend == tc.Backend &&
					got.Host == tc.Host &&
					got.Path == tc.Path
			}}
			deadline := time.Now().Add(waitTimeout)
			for time.Now().Before(deadline) {
				got := client.Do(httpclient.Request{Method: http.MethodGet, Host: tc.Host, Path: tc.Path})
				if got.Matches(want) {
					return
				}
				time.Sleep(waitTick)
			}
			errs[i] = fmt.Errorf("%s%s did not reach backend %s", tc.Host, tc.Path, tc.Backend)
		})
	}
	wg.Wait()
	s.RecordRequest()
	for _, err := range errs {
		s.Require().NoError(err)
	}
}

// expectGatewayCondition waits until the Gateway reports the condition at the
// Gateway level. A Gateway whose every listener conflicts is reported this way,
// with no per-listener status.
func (s *SharedSuite) expectGatewayCondition(
	namespace, gatewayName string,
	condType gatewayv1.GatewayConditionType,
	status metav1.ConditionStatus,
	reason gatewayv1.GatewayConditionReason,
) {
	var last string
	ok := s.Eventually(func() bool {
		gw := &gatewayv1.Gateway{}
		if err := s.IntTest().Client.Get(
			s.IntTest().Ctx,
			types.NamespacedName{Namespace: namespace, Name: gatewayName}, gw,
		); err != nil {
			last = err.Error()
			return false
		}
		last = ""
		for _, c := range gw.Status.Conditions {
			if c.Type == string(condType) && c.Status == status && c.Reason == string(reason) {
				return true
			}
			last += fmt.Sprintf(" %s=%s/%s", c.Type, c.Status, c.Reason)
		}
		return false
	}, waitTimeout, time.Second)
	s.Require().True(ok, "gateway %s/%s: want %s=%s/%s, last conditions:%s",
		namespace, gatewayName, condType, status, reason, last)
}

// expectListenerCondition waits until the Gateway reports the condition on the
// named listener.
func (s *SharedSuite) expectListenerCondition(
	namespace, gatewayName, listenerName string,
	condType gatewayv1.ListenerConditionType,
	status metav1.ConditionStatus,
	reason gatewayv1.ListenerConditionReason,
) {
	var last string
	ok := s.Eventually(func() bool {
		gw := &gatewayv1.Gateway{}
		if err := s.IntTest().Client.Get(
			s.IntTest().Ctx,
			types.NamespacedName{Namespace: namespace, Name: gatewayName}, gw,
		); err != nil {
			last = err.Error()
			return false
		}
		last = fmt.Sprintf("gateway conditions %v, listeners %d", gw.Status.Conditions, len(gw.Status.Listeners))
		for _, ls := range gw.Status.Listeners {
			last += fmt.Sprintf(" [%s:", ls.Name)
			for _, c := range ls.Conditions {
				if c.Type == string(condType) && c.Status == status && c.Reason == string(reason) {
					return true
				}
				last += fmt.Sprintf(" %s=%s/%s", c.Type, c.Status, c.Reason)
			}
			last += "]"
		}
		return false
	}, waitTimeout, time.Second)
	s.Require().True(ok, "listener %s/%s/%s: want %s=%s/%s, last condition %q",
		namespace, gatewayName, listenerName, condType, status, reason, last)
}

// expectNoListenerCondition waits for the listener to report condType at all,
// then checks that it is not present with reason.
func (s *SharedSuite) expectNoListenerCondition(
	namespace, gatewayName, listenerName string,
	condType gatewayv1.ListenerConditionType,
	reason gatewayv1.ListenerConditionReason,
) {
	var found string
	ok := s.Eventually(func() bool {
		gw := &gatewayv1.Gateway{}
		if err := s.IntTest().Client.Get(
			s.IntTest().Ctx,
			types.NamespacedName{Namespace: namespace, Name: gatewayName}, gw,
		); err != nil {
			return false
		}
		for _, ls := range gw.Status.Listeners {
			if string(ls.Name) != listenerName {
				continue
			}
			for _, c := range ls.Conditions {
				if c.Type == string(condType) {
					found = fmt.Sprintf("%s=%s/%s", c.Type, c.Status, c.Reason)
				}
			}
		}
		return true
	}, waitTimeout, time.Second)
	s.Require().True(ok)
	s.Require().NotContains(found, string(reason),
		"listener %s/%s/%s reports %s/%s", namespace, gatewayName, listenerName, condType, reason)
}
