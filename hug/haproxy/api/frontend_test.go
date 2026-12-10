// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	clientnative "github.com/haproxytech/client-native/v6"
	"github.com/haproxytech/client-native/v6/configuration"
	cfgoptions "github.com/haproxytech/client-native/v6/configuration/options"
	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/hug/reload"
	"github.com/stretchr/testify/require"
)

// frontendConfigurationClient delegates only configuration calls. This regression
// exercises the real parser and a transaction, without any HAProxy process.
type frontendConfigurationClient struct {
	clientnative.HAProxyClient
	configuration configuration.Configuration
}

func (c frontendConfigurationClient) Configuration() (configuration.Configuration, error) {
	return c.configuration, nil
}

func TestFrontendEditReplacesAndRemovesStructuredChildren(t *testing.T) {
	directory := t.TempDir()
	configurationFile := filepath.Join(directory, "haproxy.cfg")
	require.NoError(t, os.WriteFile(configurationFile, []byte(`# _version=1

global

defaults haproxytech
  mode http
  timeout connect 1s
  timeout client 1s
  timeout server 1s

frontend policy from haproxytech
  mode http
  bind 127.0.0.1:18080 name previous
  acl previous_path path_beg /previous
  http-request return status 200
  http-response set-header X-Previous stale
`), 0o600))
	// The constructor queries the version even though no commit is made. Keep
	// this parser regression independent of a system HAProxy installation, and
	// reject any unexpected attempt to start or validate a proxy process.
	versionOnlyBinary := filepath.Join(directory, "version-only-haproxy")
	require.NoError(t, os.WriteFile(versionOnlyBinary, []byte("#!/bin/sh\n[ \"$1\" = \"-v\" ] || exit 1\nprintf 'HAProxy version 3.2.0-test - unit test\\n'\n"), 0o700))
	configurationClient, err := configuration.New(context.Background(), cfgoptions.ConfigurationFile(configurationFile),
		cfgoptions.TransactionsDir(directory), cfgoptions.HAProxyBin(versionOnlyBinary))
	require.NoError(t, err)
	version, err := configurationClient.GetVersion("")
	require.NoError(t, err)
	transaction, err := configurationClient.StartTransaction(version)
	require.NoError(t, err)
	t.Cleanup(func() { _ = configurationClient.DeleteTransaction(transaction.ID) })
	recorder := reload.NewRecorder(slog.New(slog.DiscardHandler))
	client := &clientNative{
		nativeAPI:         frontendConfigurationClient{configuration: configurationClient},
		activeTransaction: transaction.ID, logger: slog.New(slog.DiscardHandler), reload: recorder,
	}
	recorder.Reset()
	t.Cleanup(recorder.Reset)

	updated := models.Frontend{
		Name: "policy", Mode: "http", From: "haproxytech", Maxconn: new(int64(1234)),
		Binds:               map[string]models.Bind{"current": {Name: "current", Address: "127.0.0.1", Port: new(int64(18081))}},
		ACLList:             []*models.ACL{{ACLName: "current_path", Criterion: "path_beg", Value: "/current"}},
		HTTPRequestRuleList: []*models.HTTPRequestRule{{Type: "return", ReturnStatusCode: new(int64(201))}},
	}
	require.NoError(t, client.FrontendEdit(updated))
	_, actual, err := configurationClient.GetStructuredFrontend("policy", transaction.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1234), *actual.Maxconn)
	require.Len(t, actual.HTTPRequestRuleList, 1)
	require.Equal(t, int64(201), *actual.HTTPRequestRuleList[0].ReturnStatusCode,
		"updating a model must replace the old executable request rule, not only update FrontendBase")
	require.Empty(t, actual.HTTPResponseRuleList, "a removed policy list must not survive in the transaction")
	require.Len(t, actual.ACLList, 1)
	require.Equal(t, "current_path", actual.ACLList[0].ACLName)
	require.Contains(t, actual.Binds, "current")
	require.NotContains(t, actual.Binds, "previous")
	require.True(t, recorder.NeedReload())

	// A second replacement removes all lists and binds. This is what deselection
	// needs: no rules from the previously selected CR may leak into the next model.
	updated.HTTPRequestRuleList, updated.ACLList, updated.Binds = nil, nil, nil
	require.NoError(t, client.FrontendEdit(updated))
	_, actual, err = configurationClient.GetStructuredFrontend("policy", transaction.ID)
	require.NoError(t, err)
	require.Empty(t, actual.HTTPRequestRuleList)
	require.Empty(t, actual.ACLList)
	require.Empty(t, actual.Binds)
}
