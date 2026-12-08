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
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// localIPv4 is a variable so the failure path can be tested.
var localIPv4 = nonLoopbackIPv4

// LocalBackendOpts configures a LocalBackend. A TLSConfig makes the backend
// terminate TLS itself, which is what a passthrough TLSRoute needs. A TCPHandler
// serves raw TCP instead of HTTP, which is what a TCPRoute needs.
type LocalBackendOpts struct {
	Handler       http.Handler
	TLSConfig     *tls.Config
	TCPHandler    func(net.Conn)
	ServiceName   string
	PortName      string
	PortNames     []string
	ServicePort   int32
	CreateService bool
}

// LocalBackend serves HTTP on a non-loopback local address and publishes a
// ready EndpointSlice for ServiceName, so envtest and the local HAProxy proxy
// real traffic to it.
type LocalBackend struct {
	server   *http.Server
	listener net.Listener
	env      Env
	ip       string
	opts     LocalBackendOpts
	port     int
	mu       sync.Mutex
}

// NewLocalBackend returns a backend; Start does the work.
func NewLocalBackend(env Env, opts LocalBackendOpts) *LocalBackend {
	if opts.PortName == "" {
		opts.PortName = "http"
	}
	if len(opts.PortNames) == 0 {
		opts.PortNames = []string{opts.PortName}
	}
	if opts.CreateService && opts.ServicePort == 0 {
		opts.ServicePort = 80
	}
	return &LocalBackend{env: env, opts: opts}
}

// ServiceName is the Service the route must reference.
func (b *LocalBackend) ServiceName() string {
	return b.opts.ServiceName
}

// Start serves the handler, optionally creates the Service, and publishes the
// EndpointSlice.
func (b *LocalBackend) Start(ctx context.Context) error {
	if b.opts.Handler == nil && b.opts.TCPHandler == nil {
		return errors.New("e2e: LocalBackend handler is nil")
	}
	if b.opts.Handler != nil && b.opts.TCPHandler != nil {
		return errors.New("e2e: LocalBackend takes one of handler and TCP handler")
	}
	if b.opts.ServiceName == "" {
		return errors.New("e2e: LocalBackend service name is empty")
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.server != nil || b.listener != nil {
		return fmt.Errorf("e2e: LocalBackend %s already started", b.opts.ServiceName)
	}

	ip, err := localIPv4()
	if err != nil {
		return fmt.Errorf("e2e: no non-loopback IPv4 address for the local backend: %w", err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		return fmt.Errorf("e2e: listen on %s: %w", ip, err)
	}
	b.ip = ip
	b.port = listener.Addr().(*net.TCPAddr).Port
	b.listener = listener
	if b.opts.TCPHandler != nil {
		go b.serveTCP(listener)
	} else {
		srv := &http.Server{Handler: b.opts.Handler, TLSConfig: b.opts.TLSConfig}
		b.server = srv
		go func() {
			if b.opts.TLSConfig != nil {
				// ServeTLS falls back to TLSConfig.Certificates when no files are given.
				_ = srv.ServeTLS(listener, "", "")
				return
			}
			_ = srv.Serve(listener)
		}()
	}

	createdService := false
	if b.opts.CreateService {
		if err := b.env.Client.Create(ctx, b.service()); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				b.closeLocked()
				return fmt.Errorf("e2e: create Service %s: %w", b.opts.ServiceName, err)
			}
		} else {
			createdService = true
		}
	}

	if err := b.env.Client.Create(ctx, b.endpointSlice()); err != nil {
		b.closeLocked()
		if createdService {
			_ = b.env.Client.Delete(ctx, b.service())
		}
		return fmt.Errorf("e2e: create EndpointSlice %s: %w", b.opts.ServiceName, err)
	}
	return nil
}

// Cleanup removes the EndpointSlice, the Service it created, and stops the
// server. It is safe to call more than once.
func (b *LocalBackend) Cleanup(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	var errs []error
	if err := b.env.Client.Delete(ctx, b.endpointSlice()); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("delete EndpointSlice %s: %w", b.opts.ServiceName, err))
	}
	if b.opts.CreateService {
		if err := b.env.Client.Delete(ctx, b.service()); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete Service %s: %w", b.opts.ServiceName, err))
		}
	}
	b.closeLocked()
	return errors.Join(errs...)
}

// Address is the server's ip:port.
func (b *LocalBackend) Address() string {
	return net.JoinHostPort(b.ip, strconv.Itoa(b.port))
}

// serveTCP accepts connections until the listener is closed and hands each to
// the configured TCP handler.
func (b *LocalBackend) serveTCP(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go b.opts.TCPHandler(conn)
	}
}

func (b *LocalBackend) closeLocked() {
	if b.server != nil {
		_ = b.server.Close()
		b.server = nil
	}
	if b.listener != nil {
		_ = b.listener.Close()
		b.listener = nil
	}
}

func (b *LocalBackend) service() *corev1.Service {
	return &corev1.Service{
		Name:      b.opts.ServiceName,
		Namespace: b.env.Namespace,
		Spec: corev1.ServiceSpec{
			Ports: []corev1.ServicePort{{
				Name:       b.opts.PortName,
				Port:       b.opts.ServicePort,
				TargetPort: intstr.FromString(b.opts.PortName),
				Protocol:   corev1.ProtocolTCP,
			}},
		},
	}
}

func (b *LocalBackend) endpointSlice() *discoveryv1.EndpointSlice {
	ports := make([]discoveryv1.EndpointPort, 0, len(b.opts.PortNames))
	for _, name := range b.opts.PortNames {
		ports = append(ports, discoveryv1.EndpointPort{
			Name:     new(name),
			Port:     new(int32(b.port)),
			Protocol: new(corev1.ProtocolTCP),
		})
	}
	return &discoveryv1.EndpointSlice{
		Name:      b.opts.ServiceName,
		Namespace: b.env.Namespace,
		Labels: map[string]string{
			discoveryv1.LabelServiceName: b.opts.ServiceName,
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{{
			Addresses: []string{b.ip},
			Conditions: discoveryv1.EndpointConditions{
				Ready:   new(true),
				Serving: new(true),
			},
		}},
		Ports: ports,
	}
}

// nonLoopbackIPv4 picks a routable local address: envtest rejects loopback
// endpoint addresses, so the backend must listen elsewhere.
func nonLoopbackIPv4() (string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ip := ipnet.IP.To4(); ip != nil && !ip.IsLoopback() {
				return ip.String(), nil
			}
		}
	}
	return "", errors.New("no non-loopback IPv4 interface address found")
}
