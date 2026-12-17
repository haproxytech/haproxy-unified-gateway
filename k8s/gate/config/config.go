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
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/mgmtports"
	"github.com/lmittmann/tint"
	"k8s.io/apimachinery/pkg/types"
	apimachineryvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/rest"
)

type GateConfigOptions []func(c *Configuration) error

type Configuration struct {
	// Initial Structured config used at startup
	InitialStructuredHaproxyConf structured.Structured
	Logger                       *slog.Logger
	LogHandler                   *logging.CategoryFilterHandler
	// TransferHaproxyConfChannel is used to send the HaproxyConfDiffs to the application
	TransferHaproxyConfChannel chan diffs.HaproxyConfDiffs
	// ApplyResultChannel carries the applier's outcome back to the controller. It
	// is status feedback only: no diff computation reads it.
	ApplyResultChannel <-chan diffs.HaproxyConfResult
	// RegexValidator checks a map_reg pattern against the dialect the HAProxy
	// that will load the map compiles it with. nil keeps the Go-only checks.
	RegexValidator maps.RegexValidator

	// RestConfig is an optional pre-built *rest.Config.
	// NOTE: setting both RestConfig and Kubeconfig will cause resolveClusterConfig to return an error.
	RestConfig *rest.Config

	// PortUnavailabilityReasons tells, per port, why no listener can be served on
	// it: this instance holds the port for one of its own management endpoints --
	// the controller metrics port, the HAProxy stats port. The socket belongs to
	// this process or to the HAProxy this controller drives, in the same network
	// namespace, so a listener there is accepted by every other check and still can
	// never be served.
	//
	// The Ingress frontend ports are deliberately absent. A Gateway listener of the
	// same protocol on one of them shares that frontend, which the Ingress frontends
	// are built to allow, so refusing the listener would take away an arrangement
	// that works. An Ingress flag naming a port above is reported as a startup
	// warning (HUGConfig.PortConfigWarnings), and the Ingress listener itself is
	// refused by this check, being a listener like any other.
	PortUnavailabilityReasons mgmtports.UnavailabilityReasons
	// ControllerPodConfig contains information about this Pod.
	ControllerPodConfig ControllerPodConfig
	//  Namespace and name of the controller conf CRD:  HugConf
	HugConfCRD types.NamespacedName
	// If we watch only 1 Gateway, the namespace and name of this Gateway can be specified here.
	// If specified, only this Gateway will be watched, otherwise all Gateways will be watched.
	GatewayNsName types.NamespacedName
	// LogHandlerType defines the type of log Handler we want: json or text
	// Default will be json
	LogHandlerType logging.LogHandlerType
	Kubeconfig     string

	// ControllerName is the name of this controller.
	// Controller will manage gateway with the same whose class has the same gatewayclasses.spec.controllerName
	ControllerName string

	// HugServiceLabelKey is the label key used to identify the HUG Kubernetes service.
	HugServiceLabelKey string

	// HugServiceLabelVal is the label value used to identify the HUG Kubernetes service.
	HugServiceLabelVal string

	// IngressClass is the value of --ingress.class: the IngressClass controller
	// suffix this instance handles. Empty means it matches the bare controller
	// name "haproxy.org/ingress-controller".
	IngressClass string

	// InstanceID is the ID of this instance of the operator.
	// Note: when registering controllers, the controller names must be built WithInstanceID. In case several instance of
	// HUG lib are instanced, in the same project, the controller names must be unique because it's used for metric labels.
	// Therefore it must be steady to avoid creating a new time series.
	InstanceID string

	// LeaderElectionConfig contains the configuration for leader election.
	LeaderElectionConfig LeaderElectionConfig
	// Namespaces is a list of namespaces to watch.
	// If empty, all namespaces are watched.
	Namespaces []string
	// HaproxyConfParams contains the needed configuration to compute the FE/BE/...
	HaproxyParams haproxy.HaproxyConfParams
	// MetricsConfig specifies the metrics config.
	MetricsConfig MetricsConfig
	// SyncPeriod is the duration we wait after handling one batch before the next one
	SyncPeriod time.Duration
	// StartupSyncPeriod is the first (at startup) duration we wait after handling one batch before the next one
	// After the first one, SyncPeriod will be used
	StartupSyncPeriod time.Duration
	// CacheResyncPeriod is the manager cache SyncPeriod
	// SyncPeriod determines the minimum frequency at which watched resources are
	// reconciled. A lower period will correct entropy more quickly, but reduce
	// responsiveness to change if there are many watched resources. Change this
	// value only if you know what you are doing. Defaults to 10 hours if unset.
	// there will a 10 percent jitter between the SyncPeriod of all controllers
	// so that all controllers will not send list requests simultaneously.
	//
	// This applies to all controllers.
	CacheResyncPeriod time.Duration
	// HTTPIngressFrontendPort is the listening port of the HTTP listener of the
	// synthetic Ingress gateway.
	HTTPIngressFrontendPort int
	// HTTPSIngressFrontendPort is the listening port of the HTTPS listener of the
	// synthetic Ingress gateway.
	HTTPSIngressFrontendPort int
	// InitialStructuredHaproxyConfOK bool
	InitialStructuredHaproxyConfOK bool
	// EmptyIngressClass, when IngressClass is set, also selects Ingresses that
	// have no ingressClassName.
	EmptyIngressClass bool
	// EnableIngress turns on Kubernetes Ingress support: the Ingress/IngressClass
	// controllers and the synthetic-gateway/Ingress tree builders. Disabled by
	// default so a pure Gateway API deployment is unaffected.
	EnableIngress bool
	// DisableIngressStatusUpdate turns off writing the LoadBalancer status
	// (status.loadBalancer.ingress) back onto managed Ingresses.
	DisableIngressStatusUpdate bool
}

// WithInstanceID prepend the provided name to the InstanceID if it exists; otherwise, it returns the name as-is.
// Note: this function must be used when registering controllers. In case several instance of HUG lib are instanced,
// in the same project, the controller name must be unique because it's used for metrics.
func (o *Configuration) WithInstanceID(name string) string {
	if o.InstanceID != "" {
		return o.InstanceID + "_" + name
	}
	return name
}

// ControllerPodConfig contains information about this Pod.
type ControllerPodConfig struct {
	// PodIP is the IP address of this Pod.
	PodIP string
	// Namespace is the namespace of this Pod.
	Namespace string
	// Name is the name of the Pod.
	Name string
}

// Validate that ControllerPodConfig fields are syntaxaly correct and returns an error if any field is incorrect.
// ControllerPodConfig.Namespace must be a valid DNS subdomain.
// ControllerPodConfig.Name must be a valid DNS subdomain.
// ControllerPodConfig.PodIP must be a valid IP address.
func (cpg *ControllerPodConfig) Validate() error {
	if cpg.Namespace == "" {
		return errors.New("namespace cannot be empty")
	}
	if errs := apimachineryvalidation.IsDNS1123Subdomain(cpg.Namespace); len(errs) != 0 {
		return fmt.Errorf("namespace %q is not a valid DNS subdomain: %s", cpg.Namespace, strings.Join(errs, ", "))
	}

	if cpg.Name == "" {
		return errors.New("name cannot be empty")
	}
	if errs := apimachineryvalidation.IsDNS1123Subdomain(cpg.Name); len(errs) != 0 {
		return fmt.Errorf("name %q is not a valid DNS subdomain: %s", cpg.Name, strings.Join(errs, ", "))
	}

	if cpg.PodIP == "" {
		return errors.New("podIP cannot be empty")
	}
	if errs := apimachineryvalidation.IsValidIP(field.NewPath("PodIP"), cpg.PodIP); len(errs) != 0 {
		return errs.ToAggregate()
	}

	return nil
}

// MetricsAuthMode defines the authentication mode for the metrics endpoint.
type MetricsAuthMode string

const (
	MetricsAuthNone     MetricsAuthMode = "none"
	MetricsAuthKubeRBAC MetricsAuthMode = "kube-rbac"
	MetricsAuthBasic    MetricsAuthMode = "basic"
)

// MetricsConfig specifies the metrics config.
type MetricsConfig struct {
	// AuthMode is the authentication mode for the metrics endpoint.
	AuthMode MetricsAuthMode
	// BasicAuthUser is the username for basic auth (when AuthMode is "basic").
	BasicAuthUser string
	// BasicAuthPassword is the password for basic auth (when AuthMode is "basic").
	BasicAuthPassword string
	// Port is the port the metrics should be exposed on.
	Port int
	// Enabled is the flag for toggling metrics on or off.
	Enabled bool
	// Secure is the flag for toggling the metrics endpoint to https.
	Secure bool
}

// LeaderElectionConfig contains the configuration for leader election.
type LeaderElectionConfig struct {
	// LockName holds the name of the leader election lock.
	LockName string
	// Enabled indicates whether leader election is enabled.
	Enabled bool
}

// CreateBaseHandler creates a base slog.Handler (JSON or tint) from a LogHandlerType.
func CreateBaseHandler(handlerType logging.LogHandlerType, defaultLevel slog.Level) slog.Handler {
	switch handlerType {
	case logging.LogHandlerTypeJSON:
		return slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
			Level: defaultLevel,
		})
	case logging.LogHandlerTypeText:
		return tint.NewTextHandler(os.Stdout, &tint.Options{
			Level:   slog.LevelDebug,
			NoColor: os.Getenv("NO_COLOR") != "",
			ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
				if a.Key == logging.LogCategoryKey || a.Key == "GVK" {
					return tint.Attr(6, a)
				}
				return a
			},
		})
	}
	return nil
}

// WrapAsCategoryFilterHandler wraps a base slog.Handler in a CategoryFilterHandler and returns both.
func WrapAsCategoryFilterHandler(baseHandler slog.Handler, defaultLevel slog.Level, categoryLevels map[v3.Category]slog.Level) (*slog.Logger, *logging.CategoryFilterHandler) {
	handler := logging.NewCategoryFilterHandler(logging.CategoryFilterHandlerParams{
		Base:                  baseHandler,
		DefaultLevel:          defaultLevel,
		DefaultCategoryLevels: categoryLevels,
		CategoryKey:           logging.LogCategoryKey,
	})
	return slog.New(handler), handler
}

func NewBaseLogger(handlerType logging.LogHandlerType, defaultLevel slog.Level, categoryLevels map[v3.Category]slog.Level) (*slog.Logger, *logging.CategoryFilterHandler) {
	baseHandler := CreateBaseHandler(handlerType, defaultLevel)
	return WrapAsCategoryFilterHandler(baseHandler, defaultLevel, categoryLevels)
}
