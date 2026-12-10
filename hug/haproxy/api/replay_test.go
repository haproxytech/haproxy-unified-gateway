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

package api

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/haproxytech/client-native/v6/configuration"
	cfgoptions "github.com/haproxytech/client-native/v6/configuration/options"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/stretchr/testify/require"
)

// newReplayTestClient builds a real parser-backed client in a transaction. It is
// what the applier holds when it replays a set whose previous attempt committed.
func newReplayTestClient(t *testing.T) *clientNative {
	t.Helper()

	directory := t.TempDir()
	configurationFile := filepath.Join(directory, "haproxy.cfg")
	require.NoError(t, os.WriteFile(configurationFile, []byte(`# _version=1

global

defaults haproxytech
  mode http
  timeout connect 1s
  timeout client 1s
  timeout server 1s
`), 0o600))

	versionOnlyBinary := filepath.Join(directory, "version-only-haproxy")
	require.NoError(t, os.WriteFile(versionOnlyBinary,
		[]byte("#!/bin/sh\n[ \"$1\" = \"-v\" ] || exit 1\nprintf 'HAProxy version 3.2.0-test - unit test\\n'\n"), 0o700))

	configurationClient, err := configuration.New(context.Background(),
		cfgoptions.ConfigurationFile(configurationFile),
		cfgoptions.TransactionsDir(directory),
		cfgoptions.HAProxyBin(versionOnlyBinary))
	require.NoError(t, err)

	version, err := configurationClient.GetVersion("")
	require.NoError(t, err)
	transaction, err := configurationClient.StartTransaction(version)
	require.NoError(t, err)
	t.Cleanup(func() { _ = configurationClient.DeleteTransaction(transaction.ID) })

	logger := slog.New(slog.DiscardHandler)
	return &clientNative{
		nativeAPI:         frontendConfigurationClient{configuration: configurationClient},
		activeTransaction: transaction.ID,
		logger:            logger,
		reload:            reload.NewRecorder(logger),
	}
}

// A failed apply is replayed: the same set is sent again, including the sections
// the previous attempt already committed. Creating an existing section must fall
// back to an edit, and deleting an absent one must succeed, or the replay wedges
// forever on a configuration that is already in the file.
func TestCreatesAndDeletesConvergeWhenReplayed(t *testing.T) {
	client := newReplayTestClient(t)

	frontend := models.Frontend{Name: "fe", Mode: "http"}
	require.NoError(t, client.FrontendCreate(frontend))
	require.NoError(t, client.FrontendCreate(frontend), "the replay must edit the section it already created")

	backend := models.Backend{Name: "be", Mode: "http"}
	require.NoError(t, client.BackendCreate(backend))
	require.NoError(t, client.BackendCreate(backend), "the replay must edit the backend it already created")

	require.NoError(t, client.FrontendDelete("already-absent"))
	require.NoError(t, client.BackendDelete("already-absent"))

	frontends, err := client.FrontendsGet()
	require.NoError(t, err)
	require.Len(t, frontends, 1)
	backends, err := client.BackendsGet()
	require.NoError(t, err)
	require.Len(t, backends, 1)
}
