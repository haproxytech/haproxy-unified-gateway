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

package storage

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A logical map key resolves to the path of this storage's layout.
func TestMapFilePathMatchesTheLayout(t *testing.T) {
	baseDir := t.TempDir()
	nested := NewMapsStorage(slog.Default(), baseDir, StructureTypeMapsDefault)
	require.Equal(t, filepath.Join(baseDir, "fe", "path_exact.map"), nested.MapFilePath("fe", "path_exact.map"))

	flat := NewMapsStorage(slog.Default(), baseDir, StructureTypeMapsFlat)
	require.Equal(t, filepath.Join(baseDir, "fe_path_exact.map"), flat.MapFilePath("fe", "fe_path_exact.map"))
}

// A failed removal must leave the in-memory state in place so a retry still
// finds the files; a successful retry then drops it.
func TestRemoveOrphanMapsDirectoriesKeepsStateOnRemovalFailure(t *testing.T) {
	for _, structureType := range []StructureType{StructureTypeMapsDefault, StructureTypeMapsFlat} {
		t.Run(string(structureType), func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("directory permissions do not apply to root")
			}
			baseDir := t.TempDir()
			s := NewMapsStorage(slog.Default(), baseDir, structureType)
			require.NoError(t, s.GetPathExactMapFile("orphan-1").WriteOnDiskIfChanged())

			require.NoError(t, os.Chmod(baseDir, 0o555))
			t.Cleanup(func() { _ = os.Chmod(baseDir, 0o755) })

			require.Error(t, s.RemoveOrphanMapsDirectories(nil))
			require.Len(t, s.GetMaps(), 1)

			require.NoError(t, os.Chmod(baseDir, 0o755))
			require.NoError(t, s.RemoveOrphanMapsDirectories(nil))
			require.Empty(t, s.GetMaps())
		})
	}
}
