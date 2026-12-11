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

package haproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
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

// applyMapsOnDisk applies the changed map entries before the configuration is
// committed: a committed configuration must never reference a file that is
// absent. A failure here fails the attempt before anything is written to the
// configuration.
func (h *AppManagerImpl) applyMapsOnDisk(mapDiffs map[diffs.MapKey]diffs.MapFileDiff) error {
	if !h.params.StoreMapsOnDisk {
		return nil
	}
	var errs utils.Errors
	for key, fileDiff := range mapDiffs {
		if err := h.applyMapFileOnDisk(key, fileDiff); err != nil {
			errs.Add(err)
		}
	}
	return errs.Result()
}

// applyMapFileOnDisk merges one file's entries into what the file already holds
// and writes the canonical result when the bytes differ. An absent file starts
// from an empty base; a delivery with no entries writes the empty placeholder.
func (h *AppManagerImpl) applyMapFileOnDisk(key diffs.MapKey, fileDiff diffs.MapFileDiff) error {
	path := h.mapsStorage.MapFilePath(key.Frontend, key.File)
	current, err := os.ReadFile(path)
	fileExists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	content := applyMapEntries(current, fileDiff.Entries, key.File, h.logger)
	if fileExists && bytes.Equal(current, content) {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return writeMapFileAtomically(dir, path, content)
}

// applyMapEntries parses the current canonical content into a key set, applies
// the entry changes, and renders the result sorted by key. Unsafe entries are
// skipped, exactly as the file framing requires.
func applyMapEntries(current []byte, entries []diffs.MapEntryDiff, fileName string, logger *slog.Logger) []byte {
	values := make(map[string]string)
	for line := range strings.SplitSeq(string(current), "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		values[key] = value
	}
	for _, entry := range entries {
		if maps.IsUnsafeEntry(entry.Key, entry.Value) {
			logger.LogAttrs(context.Background(), slog.LevelError,
				"map file entry skipped: separator in key or value",
				slog.String("map", fileName), slog.String("key", entry.Key))
			continue
		}
		if entry.Op == diffs.MapDelete {
			delete(values, entry.Key)
			continue
		}
		values[entry.Key] = entry.Value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var rendered bytes.Buffer
	for _, key := range keys {
		if values[key] == "" {
			continue
		}
		_, _ = fmt.Fprintf(&rendered, "%s %s\n", key, values[key])
	}
	return rendered.Bytes()
}

// writeMapFileAtomically writes aside and renames: HAProxy must never load a
// half-written map.
func writeMapFileAtomically(dir, path string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".map-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// syncMapsToRuntime pushes the changed map entries to the running process. A
// failed push is not an apply failure: the file on disk is the source of truth,
// so the caller forces a reload instead.
func (h *AppManagerImpl) syncMapsToRuntime(mapDiffs map[diffs.MapKey]diffs.MapFileDiff) error {
	if !h.params.RuntimeUpdateHaproxy || len(mapDiffs) == 0 {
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
	for key, fileDiff := range mapDiffs {
		if len(fileDiff.Entries) == 0 {
			continue
		}
		mapID := mapIDs[h.mapsStorage.MapFilePath(key.Frontend, key.File)]
		if mapID == "" {
			// The process has not loaded this file, so there is no map to push the
			// entries to. The file on disk is the source of truth and a reload is
			// the only way to load it: asking for one is what keeps a map-only
			// change from leaving the running process permanently stale. The client
			// also reports an empty map list when its socket deadline expires, so a
			// missing entry must never be read as "nothing to do".
			h.reload.SetReload("map %s is not loaded in the running process", key.File)
			h.logger.LogAttrs(context.Background(), slog.LevelInfo,
				"map [runtime] not loaded in the running process, reloading",
				slog.String("map", key.File))
			continue
		}
		errs.Add(h.syncMapFile(runtimeClient.ExecuteRaw, mapID, key.File, fileDiff))
	}
	return errs.Result()
}

// syncMapFile pushes every entry of one map through the runtime API,
// accumulating per-entry errors: a map is only as poisoned as its own bad
// entries, and the entries after a failing one must still be attempted.
func (h *AppManagerImpl) syncMapFile(exec rawExecutor, mapID, fileName string, fileDiff diffs.MapFileDiff) error {
	var errs utils.Errors
	for _, entry := range fileDiff.Entries {
		key := escapeSlashForRuntime(entry.Key)
		// The CLI splits on whitespace, same framing as the map file.
		if maps.IsUnsafeEntry(entry.Key, entry.Value) {
			h.logger.LogAttrs(context.Background(), slog.LevelError,
				"map [runtime] entry skipped: separator in key or value",
				slog.String("map", fileName), slog.String("key", key))
			continue
		}
		if entry.Op == diffs.MapDelete {
			h.logger.LogAttrs(context.Background(), slog.LevelDebug,
				"Deleting map [runtime] entry", slog.String("map", fileName), slog.String("key", key))
			err := rawMapCommand(exec, "del map "+mapID+" "+key)
			if err != nil {
				metrics.MapStorageOperations.WithLabelValues("runtime_delete", "error").Inc()
				h.logger.LogAttrs(
					context.Background(),
					slog.LevelError,
					"[failure] Deleting map [runtime] entry",
					logging.LogAttrMapFilePath(fileName),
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
				logging.LogAttrMapFilePath(fileName),
				slog.String("key", key),
			)
			continue
		}
		// Create and update are both an upsert: the operation is advisory.
		h.logger.LogAttrs(context.Background(), slog.LevelDebug,
			"Set map [runtime] entry", slog.String("map", fileName), slog.String("key", key))

		value := escapeValueForRuntime(entry.Value)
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
					slog.String("map", fileName),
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
			slog.String("map", fileName), slog.String("key", key))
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
