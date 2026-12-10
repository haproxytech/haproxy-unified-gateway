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

package haproxy

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/metrics"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
)

// mapRuntimeOps is the slice of the runtime client the map push needs. The real
// client satisfies it; a test provides a small fake.
type mapRuntimeOps interface {
	ExecuteRaw(command string) (string, error)
	ShowMaps() (models.Maps, error)
}

// applyMapsOnDisk writes the changed map snapshots before the configuration is
// committed: a committed configuration must never reference a file that is
// absent. A failure here fails the attempt before anything is written to the
// configuration.
func (h *AppManagerImpl) applyMapsOnDisk(snapshots map[string]*maps.MapFileState) error {
	if !h.params.StoreMapsOnDisk {
		return nil
	}
	var errs utils.Errors
	for _, snapshot := range snapshots {
		if snapshot == nil {
			continue
		}
		if err := snapshot.WriteOnDiskIfChanged(); err != nil {
			errs.Add(err)
		}
	}
	return errs.Result()
}

// syncMapsToRuntime pushes the changed map entries to the running process. A
// failed push is not an apply failure: the file on disk is the source of truth,
// so the caller forces a reload instead.
func (h *AppManagerImpl) syncMapsToRuntime(snapshots map[string]*maps.MapFileState) error {
	if !h.params.RuntimeUpdateHaproxy || len(snapshots) == 0 {
		return nil
	}

	runtimeClient := h.mapRuntime

	// One show maps for the whole pass: every changed file would otherwise pay
	// its own identical round trip, on every retry.
	shownMaps, err := runtimeClient.ShowMaps()
	if err != nil {
		h.logger.LogAttrs(context.Background(), slog.LevelError, "map [runtime] show maps error",
			logging.LogAttrError(err))
		return err
	}
	mapIDs := make(map[string]string, len(shownMaps))
	for _, shownMap := range shownMaps {
		mapIDs[shownMap.File] = "#" + shownMap.ID
	}

	var errs utils.Errors
	for _, mapData := range snapshots {
		if mapData == nil || len(mapData.Entries) == 0 {
			continue
		}
		mapID := mapIDs[mapData.Path.FullPath()]
		if mapID == "" {
			// The process has not loaded this file. The same attempt has a reload
			// pending: the config change that introduced the map also upserts its
			// frontend, and the reload loads the file applyMapsOnDisk wrote.
			h.logger.LogAttrs(context.Background(), slog.LevelInfo,
				"map [runtime] not loaded in the running process, the reload applies its file",
				slog.String("map", mapData.Path.FileName))
			continue
		}
		errs.Add(h.syncMapFile(runtimeClient.ExecuteRaw, mapID, mapData))
	}
	return errs.Result()
}

// syncMapFile pushes every entry of one map through the runtime API,
// accumulating per-entry errors: a map is only as poisoned as its own bad
// entries, and the entries after a failing one must still be attempted.
func (h *AppManagerImpl) syncMapFile(exec rawExecutor, mapID string, mapData *maps.MapFileState) error {
	var errs utils.Errors
	for entryKey, entryValue := range mapData.Entries {
		key := escapeSlashForRuntime(entryKey.Hostname)
		if entryKey.Path != "" {
			key += escapeSlashForRuntime(entryKey.Path)
		}
		routeValue := mapData.BuildValue(entryValue.DesiredValue)
		// The CLI splits on whitespace, same framing as the map file.
		if maps.IsUnsafeEntry(entryKey.Hostname+entryKey.Path, routeValue) {
			h.logger.LogAttrs(context.Background(), slog.LevelError,
				"map [runtime] entry skipped: separator in key or value",
				slog.String("map", mapData.Path.FileName), slog.String("key", key))
			continue
		}
		// if routeValue is empty, delete the entry
		if routeValue == "" {
			h.logger.LogAttrs(context.Background(), slog.LevelDebug,
				"Deleting map [runtime] entry", slog.String("map", mapData.Path.FileName), slog.String("key", key))
			err := rawMapCommand(exec, "del map "+mapID+" "+key)
			if err != nil {
				metrics.MapStorageOperations.WithLabelValues("runtime_delete", "error").Inc()
				h.logger.LogAttrs(
					context.Background(),
					slog.LevelError,
					"[failure] Deleting map [runtime] entry",
					logging.LogAttrMapFilePath(mapData.Path.FileName),
					slog.String("key", key),
					logging.LogAttrError(err),
				)
				errs.Add(err)
				continue
			}
			metrics.MapStorageOperations.WithLabelValues("runtime_delete", "ok").Inc()
			h.logger.LogAttrs(
				context.Background(),
				slog.LevelInfo,
				"[success] Deleting map [runtime] entry",
				logging.LogAttrMapFilePath(mapData.Path.FileName),
				slog.String("key", key),
			)
			continue
		}
		// else update the entry
		h.logger.LogAttrs(context.Background(), slog.LevelDebug,
			"Set map [runtime] entry", slog.String("map", mapData.Path.FileName), slog.String("key", key))

		value := escapeValueForRuntime(routeValue)
		err := rawMapCommand(exec, "set map "+mapID+" "+key+" "+value)
		if err != nil {
			if strings.Contains(err.Error(), "entry not found") {
				err = rawMapCommand(exec, "add map "+mapID+" "+key+" "+value)
			}
			if err != nil {
				metrics.MapStorageOperations.WithLabelValues("runtime_set", "error").Inc()
				h.logger.LogAttrs(
					context.Background(),
					slog.LevelError,
					"[failure] Set map [runtime] entry",
					slog.String("map", mapData.Path.FileName),
					slog.String("key", key),
					logging.LogAttrError(err),
				)
				errs.Add(err)
				continue
			}
		}
		metrics.MapStorageOperations.WithLabelValues("runtime_set", "ok").Inc()
		h.logger.LogAttrs(context.Background(), slog.LevelDebug,
			"[success] Set map [runtime] entry",
			slog.String("map", mapData.Path.FileName), slog.String("key", key))
	}
	return errs.Result()
}

// escapeSlashForRuntime escapes CLI metacharacters in a map key: the runtime
// socket splits on whitespace, and ';' separates chained commands.
func escapeSlashForRuntime(key string) string {
	return strings.ReplaceAll(key, ";", `\;`)
}

// escapeValueForRuntime escapes a map value for the runtime CLI. On-disk map
// values are written verbatim; this is the socket path only.
func escapeValueForRuntime(value string) string {
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	return strings.ReplaceAll(escaped, `;`, `\;`)
}

// rawExecutor runs one runtime CLI command and returns its raw response.
type rawExecutor func(command string) (string, error)

// rawMapCommand sends one map command through the runtime API's raw path and
// reads HAProxy's answer the way client-native's Execute does: error replies
// carry a leading "[N]:" severity code.
//
// The raw path is deliberate: client-native's Execute rejects every command
// containing ';' -- an anti-injection guard that also rejects the ESCAPED
// '\;' escapeValueForRuntime writes into conditional map values -- so a
// conditional value could never be pushed at runtime.
func rawMapCommand(exec rawExecutor, command string) error {
	out, err := exec(command)
	if err != nil {
		return fmt.Errorf("%w [%s]", err, command)
	}
	// The "[N]:" reply framing is shared with the server commands: one
	// classifier keeps the two paths from drifting.
	if err := rawRuntimeError(out); err != nil {
		return fmt.Errorf("%w [%s]", err, command)
	}
	return nil
}
