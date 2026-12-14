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
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/haproxytech/haproxy-unified-gateway/cmd/start"
	hugconfig "github.com/haproxytech/haproxy-unified-gateway/hug/configuration"
	haproxymgr "github.com/haproxytech/haproxy-unified-gateway/hug/haproxy"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/api"
	haproxyparams "github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/params"
	"github.com/haproxytech/haproxy-unified-gateway/hug/haproxy/process"
	"github.com/haproxytech/haproxy-unified-gateway/hug/jobs"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/haproxytech/haproxy-unified-gateway/hug/version"
	controller "github.com/haproxytech/haproxy-unified-gateway/k8s/gate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"

	"github.com/joho/godotenv"
)

func main() {
	_ = godotenv.Load()
	_ = version.Set()
	ctx, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGUSR1)

	// Controller HUGConfig from Flags
	hugConfig, err := hugconfig.Get()
	if err != nil {
		panic(err)
	}

	if hugConfig.JobCheckCRD {
		if err := jobs.CRDInstall(hugConfig.External.External); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("CRD refresh job completed successfully")
		return
	}

	if hugConfig.JobGWAPI != "" {
		if err := jobs.GWAPIInstall(hugConfig.External.External, hugConfig.JobGWAPI); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("Gateway API CRD installation completed successfully")
		return
	}

	fmt.Println(string(version.Logo))
	version.PrintVersion()

	// Setup Gate lib configuration from HUG binary configuration
	opts, statsFrontendPorts := start.SetupGateConfig(hugConfig)

	// Start controller
	cntlr, err := controller.New(opts)
	if err != nil {
		panic(err)
	}
	// A management port that cannot serve what its flag asks for costs only this
	// instance's own endpoint, so it is warned about and not refused. Reported
	// before anything binds, so the first failure the operator reads is the cause
	// rather than a bind error from HAProxy or from the metrics server.
	warnOnPortMisconfiguration(ctx, cntlr.Configuration.Logger, hugConfig, statsFrontendPorts)
	var wg sync.WaitGroup
	mapsStorage := storage.NewMapsStorage(cntlr.Configuration.Logger, cntlr.Configuration.HaproxyParams.MapsDir, cntlr.Configuration.HaproxyParams.StoreMapsStructureType)
	certificateStorage, err := storage.NewCertificateStorage(cntlr.Configuration.Logger,
		cntlr.Configuration.HaproxyParams.StoreCertificateStructureType, cntlr.Configuration.HaproxyParams.LinkID,
		cntlr.Configuration.HaproxyParams.CertsDir, cntlr.Configuration.HaproxyParams.CertListDir)
	if err != nil {
		panic(err)
	}

	haproxyAppManager, err := startHaproxyAppManager(ctx, &wg, &cntlr, hugConfig, mapsStorage, certificateStorage)
	if err != nil {
		panic(err)
	}

	// ----------------
	// Start the controller
	go func() {
		err := cntlr.Run(ctx, &wg, mapsStorage, certificateStorage)
		if err != nil {
			panic(err)
		}
	}()

	// --------------
	// Shutdown
	// --------------
	// refer to beginning of main
	// 	ctx, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGUSR1)
	// ctx.Done() also called on signal received
	<-ctx.Done()
	cntlr.Configuration.Logger.Info("Context cancelled: shutting down controller")
	cntlr.Configuration.Logger.Info("Graceful shutdown requested...")

	// Stop controller logic if its still running
	haproxyAppManager.Stop()

	// Wait for background goroutines to finish
	wg.Wait()
	cntlr.Configuration.Logger.Info("Graceful shutdown complete. Exiting.")
}

// startHaproxyAppManager builds the HAProxy client and the applier, wires the
// diff and result channels, and starts the applier.
func startHaproxyAppManager(
	ctx context.Context, wg *sync.WaitGroup, cntlr *controller.Controller,
	hugConfig hugconfig.HUGConfig, mapsStorage storage.MapsMaintenance,
	certificateStorage storage.CertificateMaintenance,
) (haproxymgr.AppManager, error) {
	gateconfig := cntlr.Configuration
	applierReload := reload.NewRecorder(gateconfig.Logger)
	applyResultsCh := make(chan diffs.HaproxyConfResult, 64)
	cntlr.Configuration.ApplyResultChannel = applyResultsCh

	haproxyClient, err := api.New(gateconfig.Logger.With(logging.LogAttrCategory(logging.LogCategoryHaproxyCfgMgr)), applierReload,
		gateconfig.HaproxyParams.CfgDir, gateconfig.HaproxyParams.MainCfgFile, gateconfig.HaproxyParams.HaproxyBinary,
		gateconfig.HaproxyParams.RuntimeSocket, gateconfig.HaproxyParams.PIDFile, gateconfig.HaproxyParams.AuxDir)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize haproxy API client: %w", err)
	}

	params := haproxyparams.Params{
		Test:                   hugConfig.Test,
		UseWithGopherd:         hugConfig.UseWithGopherd,
		HaproxyDirs:            hugConfig.HaproxyDirs,
		ForceRestart:           hugConfig.ForceRestartHaproxyAtStartup,
		RuntimeUpdateHaproxy:   gateconfig.HaproxyParams.RuntimeUpdateHaproxy,
		StoreMapsOnDisk:        gateconfig.HaproxyParams.StoreMapsOnDisk,
		StoreCertificateOnDisk: gateconfig.HaproxyParams.StoreCertificateOnDisk,
	}
	p := process.New(params, haproxyClient, gateconfig.Logger)
	p.SetAPI(haproxyClient)

	appManager, err := haproxymgr.NewAppManager(ctx, wg, haproxymgr.AppManagerConfig{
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
		return nil, err
	}

	appManager.Run()

	return appManager, nil
}

// warnOnPortMisconfiguration reports the flags that cannot serve what they ask
// for. A management port that cannot bind costs only this instance's own
// endpoint, so it is warned about and not refused. Reported before anything
// binds, so the first failure the operator reads is the cause rather than a bind
// error from HAProxy or from the metrics server.
func warnOnPortMisconfiguration(
	ctx context.Context, logger *slog.Logger, hugConfig hugconfig.HUGConfig, statsFrontendPorts []uint16,
) {
	for _, warning := range hugConfig.PortConfigWarnings(statsFrontendPorts) {
		logger.LogAttrs(ctx, slog.LevelWarn, warning,
			logging.LogAttrCategory(logging.LogCategoryApp))
	}
}
