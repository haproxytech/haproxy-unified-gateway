# ![HAProxy](../assets/images/haproxy-weblogo-210x49.png "HAProxy")
## Kubernetes Controller

## Options

Multiple options can be combined

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

// multiple options can be combined
controller, err := controller.New(opt.Option1(arg1), opt.Flag())
```

Available options:

| Function | Arguments |
| ---:|:--- |
| AcceptProxy |  |
| BackendNameTemplate | `template`(string) |
| CacheReSyncPeriod | `syncPeriod`(time.Duration) |
| CertStorageType | `structureType`(storage.StructureType) |
| ControllerConfCRD | `controllerConf`(types.NamespacedName) |
| ControllerName | `controllerName`(string) |
| ControllerPodConfig | `podConfig`(config.ControllerPodConfig) |
| DefaultsSectionName | `name`(string) |
| DisableIPv4 |  |
| DisableIPv6 |  |
| DisableIngressStatusUpdate | `disable`(bool) |
| EmptyIngressClass | `empty`(bool) |
| EnableIngress | `enable`(bool) |
| FrontendNameTemplate | `template`(string) |
| GWAPICompat | `compat`(bool) |
| GatewayNsName | `gatewayNsName`(types.NamespacedName) |
| HTTPIngressFrontendPort | `port`(int) |
| HTTPSIngressFrontendPort | `port`(int) |
| HaproxyConfChannel | `treeCh`(*ast.ChanType) |
| HaproxyDirs | `dirs`(haproxy.HaproxyDirs) |
| HugServiceLabel | `key`(string) |
| IPV4BindAddr | `addr`(string) |
| IPV6BindAddr | `addr`(string) |
| IngressClass | `ingressClass`(string) |
| InitialStructured | `structuredCfg`(structured.Structured) |
| InstanceID | `instanceID`(string) |
| KubeConfig | `kubeconfig`(string) |
| LeaderElectionConfig | `leaderElectionEnabled`(bool) |
| LinkID | `template`(string) |
| Logger | `handler`(slog.Handler) |
| Logging | `handlerType`(logging.LogHandlerType), `defaultLevel`(slog.Level), `logSettings`(*ast.MapType) |
| MapStorageType | `structureType`(storage.StructureType) |
| MetricsConfig | `metricsConfig`(config.MetricsConfig) |
| Namespaces | `namespaces`(*ast.ArrayType) |
| PortUnavailabilityReasons | `reasons`(mgmtports.UnavailabilityReasons) |
| RegexValidator | `validator`(maps.RegexValidator) |
| RestConfig |  |
| RuntimeUpdate | `timeout`(time.Duration) |
| ServerNameTemplate | `template`(string) |
| StartupSyncPeriod | `syncPeriod`(time.Duration) |
| StoreCertificateOnDisk | `storeOnDisk`(bool) |
| StoreMapsOnDisk | `storeOnDisk`(bool) |
| SyncPeriod | `syncPeriod`(time.Duration) |

### AcceptProxy

AcceptProxy sets accept-proxy on the binds of every frontend generated from a
Gateway listener (HTTP, HTTPS and TLS passthrough alike). Use it when the load
balancer in front of HAProxy sends the PROXY protocol header, so that the
client address HAProxy sees, logs and evaluates is the real one rather than
the load balancer's. Every connection to those binds must then carry the
header: HAProxy rejects the ones that do not.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.AcceptProxy())
```

### BackendNameTemplate


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.BackendNameTemplate(template))
```

### CacheReSyncPeriod


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.CacheReSyncPeriod(syncPeriod))
```

### CertStorageType

CertStorageType configures the storage layout used for HAProxy certificates
and crt-list files. See storage.StructureType for the supported values.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.CertStorageType(structureType))
```

### ControllerConfCRD


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.ControllerConfCRD(controllerConf))
```

### ControllerName


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.ControllerName(controllerName))
```

### ControllerPodConfig

ControllerPodConfig sets the ControllerPodConfig in the configuration.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.ControllerPodConfig(podConfig))
```

### DefaultsSectionName


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.DefaultsSectionName(name))
```

### DisableIPv4


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.DisableIPv4())
```

### DisableIPv6


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.DisableIPv6())
```

### DisableIngressStatusUpdate


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.DisableIngressStatusUpdate(disable))
```

### EmptyIngressClass


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.EmptyIngressClass(empty))
```

### EnableIngress


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.EnableIngress(enable))
```

### FrontendNameTemplate


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.FrontendNameTemplate(template))
```

### GWAPICompat

GWAPICompat answers 500 for matched rules that cannot forward: no
backendRefs, or invalid ones, for conformance.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.GWAPICompat(compat))
```

### GatewayNsName


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.GatewayNsName(gatewayNsName))
```

### HTTPIngressFrontendPort


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.HTTPIngressFrontendPort(port))
```

### HTTPSIngressFrontendPort


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.HTTPSIngressFrontendPort(port))
```

### HaproxyConfChannel


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.HaproxyConfChannel(treeCh))
```

### HaproxyDirs

HaproxyDirs sets the HAProxy directories, including the binary path used by
the applier. It does not wire a regex compile check: an embedder that has a
binary to ask supplies one with RegexValidator.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.HaproxyDirs(dirs))
```

### HugServiceLabel


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.HugServiceLabel(key))
```

### IPV4BindAddr


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.IPV4BindAddr(addr))
```

### IPV6BindAddr


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.IPV6BindAddr(addr))
```

### IngressClass


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.IngressClass(ingressClass))
```

### InitialStructured


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.InitialStructured(structuredCfg))
```

### InstanceID

InstanceID sets the instance ID in the configuration after validating its format and returns an error if invalid.
If instanceID is defined, it will be used to build the controller names. Controller names are used in metric label. So
instanceID must be steady to avoid creating a new time series.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.InstanceID(instanceID))
```

### KubeConfig


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.KubeConfig(kubeconfig))
```

### LeaderElectionConfig


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.LeaderElectionConfig(leaderElectionEnabled))
```

### LinkID


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.LinkID(template))
```

### Logger

Logger sets a custom slog.Handler in the configuration, wrapping it in a CategoryFilterHandler
to enable per-category log level filtering. Returns an error if the handler is nil.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.Logger(handler))
```

### Logging


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.Logging(handlerType, defaultLevel, logSettings))
```

### MapStorageType

MapStorageType configures the storage layout used for HAProxy map files.
See storage.StructureType for the supported values.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.MapStorageType(structureType))
```

### MetricsConfig

ControllerPodConfig sets the ControllerPodConfig of the controller.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.MetricsConfig(metricsConfig))
```

### Namespaces


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.Namespaces(namespaces))
```

### PortUnavailabilityReasons

PortUnavailabilityReasons passes, per port, the reason no listener can be served
on it because the instance already uses that port for one of its management
endpoints, so listener validation can refuse it.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.PortUnavailabilityReasons(reasons))
```

### RegexValidator

RegexValidator sets the engine check applied to map_reg patterns. A nil
validator keeps the Go-only checks, which is what an embedder without an
HAProxy binary can offer.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.RegexValidator(validator))
```

### RestConfig

RestConfig returns a functional option that sets the raw *rest.Config
on the Configuration.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.RestConfig())
```

### RuntimeUpdate

RuntimeUpdate sets the option to perform runtime commands through the runtime socket
The timeout specifies the max time to wait for the HUG application to sen the runtime.Runtime
to the library at start up.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.RuntimeUpdate(timeout))
```

### ServerNameTemplate


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.ServerNameTemplate(template))
```

### StartupSyncPeriod


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.StartupSyncPeriod(syncPeriod))
```

### StoreCertificateOnDisk

StoreCertificateOnDisk configures whether HAProxy certificates and certList are written to disk.
To choose the cert / certList layout storage, use CertStorageType.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.StoreCertificateOnDisk(storeOnDisk))
```

### StoreMapsOnDisk

StoreMapsOnDisk configures whether HAProxy map files are written to disk.
To choose the map layout storage, use MapStorageType.

Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.StoreMapsOnDisk(storeOnDisk))
```

### SyncPeriod


Example:
```go
import (
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate
  github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options
)

controller, err := controller.New(opt.SyncPeriod(syncPeriod))
```

