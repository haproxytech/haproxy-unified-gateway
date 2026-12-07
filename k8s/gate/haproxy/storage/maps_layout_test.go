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
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNestedLayoutFileFor(t *testing.T) {
	l := &nestedLayout{baseDir: "/maps"}
	bucket, path := l.fileFor("hug_http_31080", SNI_MAP)
	require.Equal(t, filepath.Join("/maps", "hug_http_31080"), bucket)
	require.Equal(t, filepath.Join("/maps", "hug_http_31080"), path.Dir)
	require.Equal(t, "sni.map", path.FileName)
}

func TestFlatLayoutFileFor(t *testing.T) {
	l := &flatLayout{baseDir: "/maps"}
	bucket, path := l.fileFor("hug_http_31080", SNI_MAP)
	require.Equal(t, "hug_http_31080", bucket)
	require.Equal(t, "/maps", path.Dir)
	require.Equal(t, "hug_http_31080_sni.map", path.FileName)
}

// Entries are read from a real directory so the tests exercise fs.DirEntry.
func TestLayoutOwnerOf(t *testing.T) {
	baseDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(baseDir, "hug_http_31080"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(baseDir, "hug_http_listener_route_exact_match_sni.map"), []byte(""), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "README"), []byte("not a map"), 0o644))
	entries, err := os.ReadDir(baseDir)
	require.NoError(t, err)

	byName := map[string]fs.DirEntry{}
	for _, entry := range entries {
		byName[entry.Name()] = entry
	}

	nested := &nestedLayout{baseDir: baseDir}
	name, ok := nested.ownerOf(byName["hug_http_31080"])
	require.True(t, ok)
	require.Equal(t, "hug_http_31080", name)
	_, ok = nested.ownerOf(byName["README"])
	require.False(t, ok)

	flat := &flatLayout{baseDir: baseDir}
	name, ok = flat.ownerOf(byName["hug_http_listener_route_exact_match_sni.map"])
	require.True(t, ok)
	require.Equal(t, "hug_http_listener_route_exact_match", name)
	_, ok = flat.ownerOf(byName["README"])
	require.False(t, ok)
	_, ok = flat.ownerOf(byName["hug_http_31080"])
	require.False(t, ok)
}

func TestNestedLayoutRemoveFrontend(t *testing.T) {
	baseDir := t.TempDir()
	l := &nestedLayout{baseDir: baseDir, logger: slog.Default()}
	dir := filepath.Join(baseDir, "frontend-1")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sni.map"), []byte(""), 0o644))

	require.NoError(t, l.removeFrontend("frontend-1"))
	require.NoDirExists(t, dir)
	require.NoError(t, l.removeFrontend("frontend-1")) // idempotent
}

func TestFlatLayoutRemoveFrontend(t *testing.T) {
	baseDir := t.TempDir()
	l := &flatLayout{baseDir: baseDir, logger: slog.Default()}
	mapFile := filepath.Join(baseDir, getMapFileName("frontend-1", SNI_MAP))
	foreignFile := filepath.Join(baseDir, "README")
	require.NoError(t, os.WriteFile(mapFile, []byte(""), 0o644))
	require.NoError(t, os.WriteFile(foreignFile, []byte("not a map"), 0o644))

	require.NoError(t, l.removeFrontend("frontend-1"))
	require.NoFileExists(t, mapFile)
	require.FileExists(t, foreignFile)
	require.NoError(t, l.removeFrontend("frontend-1")) // idempotent
}
