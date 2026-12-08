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
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newFakeEnv(t *testing.T) Env {
	t.Helper()
	scheme := k8sruntime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add core scheme: %v", err)
	}
	if err := discoveryv1.AddToScheme(scheme); err != nil {
		t.Fatalf("add discovery scheme: %v", err)
	}
	return Env{
		Ctx:       t.Context(),
		Client:    fake.NewClientBuilder().WithScheme(scheme).Build(),
		Namespace: "test",
	}
}

func splitAddress(t *testing.T, address string) (string, int32) {
	t.Helper()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("split %q: %v", address, err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("parse port %q: %v", port, err)
	}
	return host, int32(portNumber)
}

func TestLocalBackendStartCreatesReadyEndpointSlice(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		PortName:    "http",
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = backend.Cleanup(context.Background()) })

	var slice discoveryv1.EndpointSlice
	if err := env.Client.Get(env.Ctx, types.NamespacedName{Namespace: env.Namespace, Name: "blue"}, &slice); err != nil {
		t.Fatalf("get endpoint slice: %v", err)
	}
	if label := slice.Labels[discoveryv1.LabelServiceName]; label != "blue" {
		t.Errorf("service label: got %q, want blue", label)
	}
	if len(slice.Endpoints) != 1 {
		t.Fatalf("endpoints: got %d, want 1", len(slice.Endpoints))
	}
	host, port := splitAddress(t, backend.Address())
	if got := slice.Endpoints[0].Addresses; len(got) != 1 || got[0] != host {
		t.Errorf("addresses: got %v, want [%s]", got, host)
	}
	if !*slice.Endpoints[0].Conditions.Ready || !*slice.Endpoints[0].Conditions.Serving {
		t.Error("endpoint must be ready and serving")
	}
	if len(slice.Ports) != 1 {
		t.Fatalf("ports: got %d, want 1", len(slice.Ports))
	}
	if got := *slice.Ports[0].Name; got != "http" {
		t.Errorf("port name: got %q, want http", got)
	}
	if got := *slice.Ports[0].Port; got != port {
		t.Errorf("port: got %d, want %d", got, port)
	}
}

func TestLocalBackendCleanupDeletesEndpointSlice(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := backend.Cleanup(env.Ctx); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	var slice discoveryv1.EndpointSlice
	err := env.Client.Get(env.Ctx, types.NamespacedName{Namespace: env.Namespace, Name: "blue"}, &slice)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("endpoint slice still present: %v", err)
	}
}

func TestLocalBackendCleanupIsIdempotent(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := backend.Cleanup(env.Ctx); err != nil {
		t.Fatalf("first cleanup: %v", err)
	}
	if err := backend.Cleanup(env.Ctx); err != nil {
		t.Fatalf("second cleanup: %v", err)
	}
}

func TestLocalBackendRejectsNilHandler(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{ServiceName: "blue"})

	err := backend.Start(env.Ctx)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "handler") {
		t.Fatalf("error: got %v, want one mentioning the handler", err)
	}
}

func TestLocalBackendCanCreateService(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName:   "blue",
		Handler:       Static(http.StatusOK, nil, "blue"),
		CreateService: true,
		ServicePort:   80,
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}

	var service corev1.Service
	if err := env.Client.Get(env.Ctx, types.NamespacedName{Namespace: env.Namespace, Name: "blue"}, &service); err != nil {
		t.Fatalf("get service: %v", err)
	}
	if len(service.Spec.Ports) != 1 {
		t.Fatalf("service ports: got %d, want 1", len(service.Spec.Ports))
	}
	if got := service.Spec.Ports[0].Name; got != "http" {
		t.Errorf("service port name: got %q, want http", got)
	}
	if got := service.Spec.Ports[0].Port; got != 80 {
		t.Errorf("service port: got %d, want 80", got)
	}

	if err := backend.Cleanup(env.Ctx); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	err := env.Client.Get(env.Ctx, types.NamespacedName{Namespace: env.Namespace, Name: "blue"}, &service)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("service still present: %v", err)
	}
}

func TestLocalBackendPublishesMultiplePortNames(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		PortNames:   []string{"http", "https"},
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = backend.Cleanup(context.Background()) })

	var slice discoveryv1.EndpointSlice
	if err := env.Client.Get(env.Ctx, types.NamespacedName{Namespace: env.Namespace, Name: "blue"}, &slice); err != nil {
		t.Fatalf("get endpoint slice: %v", err)
	}
	if len(slice.Ports) != 2 {
		t.Fatalf("ports: got %d, want 2", len(slice.Ports))
	}
	_, port := splitAddress(t, backend.Address())
	names := map[string]bool{}
	for _, endpointPort := range slice.Ports {
		names[*endpointPort.Name] = true
		if *endpointPort.Port != port {
			t.Errorf("port for %q: got %d, want %d", *endpointPort.Name, *endpointPort.Port, port)
		}
	}
	if !names["http"] || !names["https"] {
		t.Fatalf("port names: got %v, want http and https", names)
	}
}

// A TLSRoute in passthrough mode hands the TLS session to the backend, so the
// backend, not HAProxy, terminates it. TLSConfig makes the local backend serve
// exactly that.
func TestLocalBackendServesTLS(t *testing.T) {
	env := newFakeEnv(t)
	tlsConfig, err := SelfSignedTLSConfig("blue.local")
	if err != nil {
		t.Fatalf("build TLS config: %v", err)
	}
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		PortName:    "https",
		TLSConfig:   tlsConfig,
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = backend.Cleanup(context.Background()) })

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		ServerName:         "blue.local",
		InsecureSkipVerify: true, // test-only client
	}}}
	response, err := client.Get("https://" + backend.Address() + "/")
	if err != nil {
		t.Fatalf("get over TLS: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.StatusCode != http.StatusOK || string(body) != "blue" {
		t.Fatalf("response: status=%d body=%q, want 200 %q", response.StatusCode, body, "blue")
	}
}

// A TCPRoute forwards raw bytes, so its backend neither speaks HTTP nor
// terminates TLS: it just echoes what it receives.
func TestLocalBackendServesTCP(t *testing.T) {
	env := newFakeEnv(t)
	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		PortName:    "https",
		TCPHandler: func(conn net.Conn) {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		},
	})
	if err := backend.Start(env.Ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = backend.Cleanup(context.Background()) })

	conn, err := net.Dial("tcp", backend.Address())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	payload := []byte("ping")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	echo := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, echo); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(echo) != string(payload) {
		t.Fatalf("echo: got %q, want %q", echo, payload)
	}
}

func TestLocalBackendStartFailsWithoutAddress(t *testing.T) {
	env := newFakeEnv(t)
	original := localIPv4
	localIPv4 = func() (string, error) { return "", errors.New("none") }
	t.Cleanup(func() { localIPv4 = original })

	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	err := backend.Start(env.Ctx)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "non-loopback") {
		t.Fatalf("error: got %v, want one mentioning a non-loopback address", err)
	}
}

// TestLocalBackendStartFailureClosesServer forces the EndpointSlice create to
// fail. Start must close the server without the serve goroutine touching a
// server field that has already been reset.
func TestLocalBackendStartFailureClosesServer(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	env := newFakeEnv(t)
	existing := &discoveryv1.EndpointSlice{
		Name: "blue", Namespace: env.Namespace,
	}
	if err := env.Client.Create(env.Ctx, existing); err != nil {
		t.Fatalf("seed endpoint slice: %v", err)
	}

	backend := NewLocalBackend(env, LocalBackendOpts{
		ServiceName: "blue",
		Handler:     Static(http.StatusOK, nil, "blue"),
	})
	if err := backend.Start(env.Ctx); err == nil {
		t.Fatal("start: got nil, want an EndpointSlice create error")
	}

	// Let the serve goroutine run. Before the fix it reads a nil server field
	// and panics, failing the test binary.
	time.Sleep(20 * time.Millisecond)
}
