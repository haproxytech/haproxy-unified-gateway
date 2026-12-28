//
// Copyright 2025 HAProxy Technologies LLC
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
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/haproxytech/client-native/v6/runtime"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/cmd/start"
	defaults "github.com/haproxytech/haproxy-unified-gateway/fs/usr/local/hug"
	haproxymgr "github.com/haproxytech/haproxy-unified-gateway/hug/haproxy"
	hapapi "github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	haproxyparams "github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	"github.com/haproxytech/haproxy-unified-gateway/hug/jobs/gwapi"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	gate "github.com/haproxytech/haproxy-unified-gateway/k8s/gate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	opt "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"

	"github.com/go-logr/logr"
	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	discoveryV1 "k8s.io/api/discovery/v1"
	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/kubectl/pkg/scheme"
	ctrlruntime "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimeconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"
)

func init() {
	utilruntime.Must(v3.AddToScheme(scheme.Scheme))
	utilruntime.Must(v1.AddToScheme(scheme.Scheme))
	utilruntime.Must(discoveryV1.AddToScheme(scheme.Scheme))
	utilruntime.Must(apiext.AddToScheme(scheme.Scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme.Scheme))
	utilruntime.Must(gatewayv1.Install(scheme.Scheme))
	utilruntime.Must(gatewayv1beta1.Install(scheme.Scheme))
}

const (
	controllerNs = "haproxy-controller"
)

var hugConfNsName = types.NamespacedName{
	Namespace: "test",
	Name:      "hugconf",
}

type IntTest struct {
	Ctx               context.Context
	Client            ctrlruntimeclient.Client
	RuntimeClient     runtime.Runtime
	HaproxyClient     hapapi.HAProxyClient
	appManager        haproxymgr.AppManager
	idleWaiter        haproxymgr.ApplyIdleWaiter
	TestEnv           *envtest.Environment
	cancel            context.CancelFunc
	mgrStopped        chan struct{}
	PortMap           map[int]int // template port → unique ephemeral port for this test run
	Namespace         string
	HaproxyCfgDir     string
	RuntimeSocketPath string
	PIDFilePath       string
	// AuxDir is HAProxy's second configuration source for this suite.
	AuxDir string
	// MapStorageType and CertStorageType are the storage layouts the suite
	// runs with, resolved from HUG_MAP_STORAGE_TYPE and HUG_CERT_STORAGE_TYPE.
	MapStorageType  storage.StructureType
	CertStorageType storage.StructureType
	// ExtraNamespaces are created and watched in addition to Namespace, so a
	// suite can serve several namespaces from one controller and data plane.
	ExtraNamespaces []string
	// EnableAuxDir creates AuxDir before HAProxy and the applier start, so both
	// see the same configuration sources: the runtime arguments and the
	// validation.
	EnableAuxDir bool
	// EnableIngress opts the controller under test into Kubernetes Ingress
	// support. Off by default so suites that don't exercise Ingress do not get
	// the synthetic gateway's extra frontends.
	EnableIngress bool
	// GWAPICompat switches backendless-rule responses from the legacy 404
	// to the spec-mandated 500.
	GWAPICompat bool
}

func NewIntTest(t *testing.T, crdRelativePath string, levelsUp int) (test IntTest, err error) {
	ctx, cancel := context.WithCancel(t.Context())
	g := gomega.NewWithT(t)

	// Namespace
	namespace, err := utils.GetIntTestNamespace(levelsUp)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	portMap := utils.DerivePortMap(namespace, utils.TemplatePorts)

	testEnvVersion := os.Getenv("ENVTEST_VERSION")
	installPath := os.Getenv("KUBEBUILDER_ASSETS")

	// Gateway API CRDs: use embedded version, controlled by GWAPI_VERSION env var.
	// Defaults to v1.7.0.
	gwapiVersion := os.Getenv("GWAPI_VERSION")
	if gwapiVersion == "" {
		gwapiVersion = "1.7.0"
	}
	gatewayCRDsPath, errTmp := os.MkdirTemp("", "gwapi-crds-*")
	g.Expect(errTmp).ToNot(gomega.HaveOccurred())
	t.Cleanup(func() { _ = os.RemoveAll(gatewayCRDsPath) })
	errWrite := gwapi.WriteCRDsToDir(gwapiVersion, gatewayCRDsPath)
	g.Expect(errWrite).ToNot(gomega.HaveOccurred())
	t.Logf("using embedded Gateway API CRDs v%s", gwapiVersion)
	hugCRDsPath := filepath.Join(crdRelativePath, "../../../api/definition")

	testEnv := &envtest.Environment{
		CRDDirectoryPaths: []string{
			hugCRDsPath,
			gatewayCRDsPath,
		},
		ErrorIfCRDPathMissing:       true,
		DownloadBinaryAssets:        true,
		DownloadBinaryAssetsVersion: testEnvVersion,
		BinaryAssetsDirectory:       installPath,
		ControlPlaneStartTimeout:    30 * time.Second,
	}

	storageTypes, err := storage.StorageTypesFromEnv()
	if err != nil {
		cancel()
		return test, err
	}

	test = IntTest{
		Ctx:             ctx,
		cancel:          cancel,
		TestEnv:         testEnv,
		Namespace:       namespace,
		PortMap:         portMap,
		MapStorageType:  storageTypes.Maps,
		CertStorageType: storageTypes.Certs,
	}

	return test, nil
}

func (test *IntTest) StartTestEnv(t *testing.T) { //revive:disable:function-length
	test.mgrStopped = make(chan struct{})
	// Bootstrapping test environment.
	ctrlruntime.SetLogger(logr.Discard())
	cfg, err := test.TestEnv.Start()
	g := gomega.NewWithT(t)

	g.Expect(err).ToNot(gomega.HaveOccurred(), "failed to start test envtest")
	g.Expect(cfg).ToNot(gomega.BeNil())
	// metricsConfig := config.MetricsConfig{
	// 	Port:    6062,
	// 	Enabled: false,
	// 	Secure:  false,
	// }

	// Controller HUGConfig
	hugConfig := hugConfig(test, t)
	test.PIDFilePath = hugConfig.HaproxyDirs.PIDFile

	// A run that died before its teardown leaves master processes holding this
	// suite's ports. They serve a stale configuration beside the current worker,
	// so the kernel splits the suite's traffic between two configurations.
	killStaleHaproxyByMasterSocket(t, hugConfig.HaproxyDirs.MasterSocket)

	// Cleanup configDir
	err = os.RemoveAll(hugConfig.HaproxyDirs.CfgDir)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// The aux directory must exist before HAProxy and the applier start: it is
	// captured once, both for the runtime arguments and for the validation.
	test.AuxDir = hugConfig.HaproxyDirs.AuxDir
	if test.EnableAuxDir {
		err = os.MkdirAll(test.AuxDir, 0o755)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}

	// Write the kubeconfig file
	kubeconfigPath, err := WriteKubeconfig(cfg, hugConfig.HaproxyDirs.CfgDir)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	t.Logf("kubeconfig path: %s", kubeconfigPath)

	// Ensure route.lua is present in the test HAProxy cfg dir so HAProxy can load it when
	// the controller emits `lua-load-per-thread route.lua` / `http-request lua.route`.
	// We embed the repository copy of route.lua into the test binary so tests don't
	// rely on the process working directory or external files. In CI the HAProxy process
	// may be started with a different working directory, so we also rewrite the
	// embedded haproxy.cfg to reference the absolute path to the copied route.lua file.
	dstRoute := filepath.Join(hugConfig.HaproxyDirs.CfgDir, "route.lua")
	if _, err := os.Stat(dstRoute); os.IsNotExist(err) {
		err := os.WriteFile(dstRoute, []byte(defaults.RouteLua), 0o644)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}

	// Rewrite the embedded initial HAProxy config so lua-load-per-thread references
	// the absolute path to the copied route.lua file. This guarantees HAProxy can
	// open the file regardless of the process working directory in CI.
	modifiedCfg := defaults.HaproxyCfg
	// Replace the simple filename directive if present.
	if strings.Contains(modifiedCfg, "lua-load-per-thread route.lua") {
		modifiedCfg = strings.ReplaceAll(modifiedCfg, "lua-load-per-thread route.lua", fmt.Sprintf("lua-load-per-thread %s", dstRoute))
	}
	if strings.Contains(modifiedCfg, "/var/run/haproxy-runtime-api.sock") {
		modifiedCfg = strings.ReplaceAll(modifiedCfg, "/var/run/haproxy-runtime-api.sock", hugConfig.HaproxyDirs.RuntimeSocket)
	}
	if strings.Contains(modifiedCfg, "/var/run/haproxy.pid") {
		modifiedCfg = strings.ReplaceAll(modifiedCfg, "/var/run/haproxy.pid", hugConfig.HaproxyDirs.PIDFile)
	}
	if strings.Contains(modifiedCfg, "/var/run/haproxy/health.sock") {
		dir := path.Join(os.TempDir(), "hug")
		err = os.MkdirAll(dir, 0o755)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		modifiedCfg = strings.ReplaceAll(modifiedCfg, "/var/run/haproxy/health.sock", path.Join(dir, "health.sock"))
	}
	err = writeInitialHaproxyCfg(hugConfig.HaproxyDirs.MainCfgFile, modifiedCfg)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// Setup Gate lib configuration from HUG binary configuration
	opts, _ := start.SetupGateConfig(hugConfig)
	opts = append(opts,
		opt.MapStorageType(test.MapStorageType),
		opt.CertStorageType(test.CertStorageType),
	)

	skipNameValidation := true
	mgr, err := ctrlruntime.NewManager(cfg, ctrlruntime.Options{
		Scheme:  scheme.Scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		Controller: ctrlruntimeconfig.Controller{
			SkipNameValidation: &skipNameValidation,
		},
	})
	g.Expect(err).ToNot(gomega.HaveOccurred())

	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: scheme.Scheme})
	test.Client = client
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// Create the test Namespace
	err = test.createNamespace(test.Namespace)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// Create controller namespace.
	err = test.createNamespace(controllerNs)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// Create the extra namespaces the suite serves from the same data plane.
	for _, ns := range test.ExtraNamespaces {
		err = test.createNamespace(ns)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}

	gateconfig := config.Configuration{}
	g.Expect(gateconfig.ApplyDefaults()).To(gomega.Succeed())

	for _, o := range opts {
		_ = o(&gateconfig)
	}
	logrLoggerFromSlog := logr.FromSlogHandler(gateconfig.LogHandler)
	ctrlruntime.SetLogger(logrLoggerFromSlog)

	// find and kill any running haproxy
	//	test.killAnyRunningHaproxy(t, gateconfig.HaproxyParams.HaproxyBinary)
	// // ----------------
	// // Start Haproxy App manager
	var wg sync.WaitGroup
	test.HaproxyCfgDir = gateconfig.HaproxyParams.CfgDir
	test.RuntimeSocketPath = gateconfig.HaproxyParams.RuntimeSocket
	applierReload := reload.NewRecorder(gateconfig.Logger)
	applyResultsCh := make(chan diffs.HaproxyConfResult, 64)
	gateconfig.ApplyResultChannel = applyResultsCh
	haproxyClient, err := hapapi.New(gateconfig.Logger, applierReload, gateconfig.HaproxyParams.CfgDir,
		gateconfig.HaproxyParams.MainCfgFile, gateconfig.HaproxyParams.HaproxyBinary, gateconfig.HaproxyParams.RuntimeSocket, gateconfig.HaproxyParams.PIDFile,
		gateconfig.HaproxyParams.AuxDir)
	if err != nil {
		err = fmt.Errorf("failed to initialize haproxy API client: %w", err)
		panic(err)
	}
	params := haproxyparams.Params{
		Test:                   hugConfig.Test,
		UseWithGopherd:         hugConfig.UseWithGopherd,
		HaproxyDirs:            hugConfig.HaproxyDirs,
		ForceRestart:           true,
		RuntimeUpdateHaproxy:   gateconfig.HaproxyParams.RuntimeUpdateHaproxy,
		StoreMapsOnDisk:        gateconfig.HaproxyParams.StoreMapsOnDisk,
		StoreCertificateOnDisk: gateconfig.HaproxyParams.StoreCertificateOnDisk,
	}
	p := process.New(params, haproxyClient, gateconfig.Logger)
	p.SetAPI(haproxyClient)
	mapsStorage := storage.NewMapsStorage(gateconfig.Logger, gateconfig.HaproxyParams.MapsDir, test.MapStorageType)
	certificateStorage, err := storage.NewCertificateStorage(gateconfig.Logger,
		test.CertStorageType, gateconfig.HaproxyParams.LinkID,
		gateconfig.HaproxyParams.CertsDir, gateconfig.HaproxyParams.CertListDir)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// // ----------------
	// // Start Haproxy App manager
	haproxyAppManager, err := haproxymgr.NewAppManager(test.Ctx, &wg, haproxymgr.AppManagerConfig{
		HaproxyCfgCh:       gateconfig.TransferHaproxyConfChannel,
		ResultsCh:          applyResultsCh,
		Initial:            gateconfig.InitialStructuredHaproxyConf,
		HaproxyClient:      haproxyClient,
		Process:            p,
		Params:             params,
		Logger:             gateconfig.Logger,
		MapsStorage:        mapsStorage,
		CertificateStorage: certificateStorage,
	})
	if err != nil {
		panic(err)
	}

	// haproxyAppManager, runtimeClient := start.NewAppManager(test.Ctx, &wg, gatecontrollercfg, hugConfig)
	test.RuntimeClient = haproxyClient.RuntimeClient()

	haproxyAppManager.Run()
	test.HaproxyClient = haproxyAppManager.HaproxyClient()
	test.appManager = haproxyAppManager
	if waiter, ok := haproxyAppManager.(haproxymgr.ApplyIdleWaiter); ok {
		test.idleWaiter = waiter
	}

	err = gate.Add(test.Ctx, gateconfig, mgr, mapsStorage, certificateStorage)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	go func() {
		defer close(test.mgrStopped) // Signal when manager exits
		if err := mgr.Start(test.Ctx); err != nil {
			t.Errorf("failed to start manager: %s", err)
			return
		}
	}()
}

// WaitForApplyIdle blocks until the applier has drained its queue. A case that
// reads a file the applier writes must call it instead of assuming the batch
// that produced the change has already been applied.
func (test *IntTest) WaitForApplyIdle(ctx context.Context) error {
	if test.idleWaiter == nil {
		return errors.New("the applier does not expose an idle signal")
	}
	return test.idleWaiter.WaitForApplyIdle(ctx)
}

func (test *IntTest) StopTestEnv(t *testing.T) {
	g := gomega.NewWithT(t)

	// delete test Namespace
	err := test.cleanupNamespace(test.Namespace)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// delete the extra namespaces
	for _, ns := range test.ExtraNamespaces {
		err = test.cleanupNamespace(ns)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}

	// delete the controller namespace
	err = test.cleanupNamespace(controllerNs)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	// Clean up and stop controller.
	test.cancel()

	// Wait for the manager to shut down gracefully
	select {
	case <-test.mgrStopped:
		t.Log("Controller manager stopped gracefully")
	case <-time.After(30 * time.Second): // Match or exceed envtest timeout
		t.Log("Timeout waiting for controller manager to stop")
	}

	// Now it is safer to stop the environment
	if err := test.TestEnv.Stop(); err != nil {
		t.Fatalf("failed to stop testEnv: %s", err)
	}
}

// processUsesMasterSocket reports whether a process command line names this
// suite's master socket. HAProxy passes the socket as a single argument with a
// ",level,admin" suffix, and workers inherit the master's command line.
func processUsesMasterSocket(cmdline []string, masterSocket string) bool {
	if masterSocket == "" || len(cmdline) == 0 || filepath.Base(cmdline[0]) != "haproxy" {
		return false
	}
	for _, arg := range cmdline {
		if strings.Contains(arg, masterSocket) {
			return true
		}
	}
	return false
}

// killStaleHaproxyByMasterSocket kills the HAProxy processes a previous run of
// this suite left behind. They keep the suite's ports bound with SO_REUSEPORT,
// so requests are split between them and the current worker, and the ones that
// land on a stale process are answered from its own configuration and maps.
// Sibling suites are untouched: each has its own master socket path.
func killStaleHaproxyByMasterSocket(t *testing.T, masterSocket string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		pids := haproxyPIDsUsingMasterSocket(masterSocket)
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Signal(syscall.SIGKILL)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("stale HAProxy processes still hold %s: %v", masterSocket, pids)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func haproxyPIDsUsingMasterSocket(masterSocket string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if processUsesMasterSocket(strings.Split(string(raw), "\x00"), masterSocket) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (test *IntTest) StopHaproxy(t *testing.T) {
	data, err := os.ReadFile(test.PIDFilePath)
	if err != nil {
		t.Logf("StopHaproxy: could not read PID file %s: %v", test.PIDFilePath, err)
		return
	}
	pidStr := strings.TrimSpace(string(data))
	var pid int
	if _, err := fmt.Sscanf(pidStr, "%d", &pid); err != nil {
		t.Logf("StopHaproxy: invalid PID in file %s: %v", test.PIDFilePath, err)
		return
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		t.Logf("StopHaproxy: could not find process %d: %v", pid, err)
		return
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Logf("StopHaproxy: could not signal process %d: %v", pid, err)
	}
}

// func (test *IntTest) killAnyRunningHaproxy(t *testing.T, haproxyBinary string) {
// 	g := gomega.NewWithT(t)
// 	if !utils.WaitFor(test.Ctx, interval, timeout, func() bool {
// 		pid, err := findPID(haproxyBinary, "tmp/hug")
// 		if err == nil {
// 			p, errF := os.FindProcess(pid)
// 			g.Expect(errF).ToNot(gomega.HaveOccurred())

// 			errS := p.Signal(syscall.SIGKILL)
// 			g.Expect(errS).ToNot(gomega.HaveOccurred())
// 			return false
// 		} else {
// 			return true
// 		}
// 	}) {
// 		t.Fatal("could not stop haproxy")
// 	}
// }

func (test *IntTest) createNamespace(ns string) error {
	err := utils.CreateRuntimeObject(test.Ctx, test.Client, &v1.Namespace{
		Name: ns,
	}, true)
	return err
}

func (test *IntTest) cleanupNamespace(ns string) error {
	err := utils.DeleteRuntimeObject(test.Ctx, test.Client, &v1.Namespace{
		Name: ns,
	}, true)
	return err
}

// WriteKubeconfig writes the given rest.Config to a kubeconfig file.
// It returns the path to the file and an error if it fails.
func WriteKubeconfig(cfg *rest.Config, rootPath string) (string, error) {
	// Create a clientcmdapi.Config object from the rest.Config
	clusters := make(map[string]*api.Cluster)
	clusters["envtest-cluster"] = &api.Cluster{
		Server:                   cfg.Host,
		CertificateAuthorityData: cfg.CAData,
	}

	authInfos := make(map[string]*api.AuthInfo)
	authInfos["envtest-user"] = &api.AuthInfo{
		ClientCertificateData: cfg.CertData,
		ClientKeyData:         cfg.KeyData,
	}

	contexts := make(map[string]*api.Context)
	contexts["envtest-context"] = &api.Context{
		Cluster:   "envtest-cluster",
		AuthInfo:  "envtest-user",
		Namespace: "default", // or whatever namespace you're testing in
	}

	kubeconfig := &api.Config{
		Kind:           "Config",
		APIVersion:     "v1",
		Clusters:       clusters,
		AuthInfos:      authInfos,
		Contexts:       contexts,
		CurrentContext: "envtest-context",
	}

	// Create a temporary file to write the kubeconfig to
	kubeconfigPath := filepath.Join(rootPath, "kubeconfig")
	if err := clientcmd.WriteToFile(*kubeconfig, kubeconfigPath); err != nil {
		return "", fmt.Errorf("failed to write kubeconfig file: %w", err)
	}
	return kubeconfigPath, nil
}

// writeInitialHaproxyCfg writes a string to a file at the specified path.
func writeInitialHaproxyCfg(dstFile, content string) error {
	// Use os.WriteFile which is a convenience function
	// to write a byte slice to a file. It handles opening, writing, and closing.
	// We convert the string to a byte slice.
	err := os.WriteFile(dstFile, []byte(content), 0o644)
	if err != nil {
		return fmt.Errorf("could not write string to file: %w", err)
	}
	return nil
}

// findPID finds the PID of a process that matches the given filters.
// func findPID(processName, filterArg string) (int, error) {
// 	// Use pgrep with the -a flag to list the full command line of processes.
// 	cmd := exec.Command("pgrep", "-af", processName)
// 	var out bytes.Buffer
// 	cmd.Stdout = &out

// 	if err := cmd.Run(); err != nil {
// 		// pgrep returns an error if no process is found, which is a normal case.
// 		// We'll return a more specific message if the command itself fails.
// 		if _, ok := err.(*exec.ExitError); ok {
// 			return 0, fmt.Errorf("no process found matching '%s'", processName)
// 		}
// 		return 0, fmt.Errorf("failed to run pgrep: %w", err)
// 	}

// 	// Split the output into lines to process each process entry.
// 	lines := strings.Split(out.String(), "\n")

// 	// Iterate over each line and apply the additional filter.
// 	for _, line := range lines {
// 		if strings.Contains(line, filterArg) {
// 			// Found a matching line. Now, extract the PID (the first word).
// 			fields := strings.Fields(line)
// 			if len(fields) > 0 {
// 				pid, err := strconv.Atoi(fields[0])
// 				if err != nil {
// 					return 0, fmt.Errorf("failed to parse PID from line '%s': %w", line, err)
// 				}
// 				// Return the first matching PID found.
// 				return pid, nil
// 			}
// 		}
// 	}

// 	return 0, fmt.Errorf("no process found matching both '%s' and '%s'", processName, filterArg)
// }
