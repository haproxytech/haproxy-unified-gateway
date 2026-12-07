package storage

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/stretchr/testify/require"
)

func TestDeleteMapsDirectoryForFrontend(t *testing.T) {
	logger := slog.Default()
	flatStorage := NewMapsStorage(logger, t.TempDir(), StructureTypeMapsFlat)

	ft1MapsStateFile := createMapsForFrontend(flatStorage, "frontend-1")
	ft2MapsStateFile := createMapsForFrontend(flatStorage, "frontend-2")

	for _, frontendDir := range flatStorage.GetMaps() {
		for _, mapState := range frontendDir {
			require.NoError(t, mapState.WriteOnDiskIfChanged())
		}
	}

	// check that maps are written to disk
	for _, state := range ft1MapsStateFile {
		require.FileExists(t, state.Path.FullPath())
	}

	for _, state := range ft2MapsStateFile {
		require.FileExists(t, state.Path.FullPath())
	}

	// delete maps for frontend-1 and check only maps for frontend-2 are left
	err := flatStorage.DeleteMapsDirectoryForFrontend("frontend-1")
	require.NoError(t, err)

	for _, state := range ft1MapsStateFile {
		require.NoFileExists(t, state.Path.FullPath())
	}

	for _, state := range ft2MapsStateFile {
		require.FileExists(t, state.Path.FullPath())
	}
}

func TestFlatDeleteMapsDirectoryForFrontendWithoutTrackedState(t *testing.T) {
	baseDir := t.TempDir()
	flatStorage := NewMapsStorage(slog.Default(), baseDir, StructureTypeMapsFlat)

	// Files written by a previous process: on disk, but unknown to this storage
	// instance, as for a frontend of the configuration loaded at startup.
	staleFilePath := filepath.Join(baseDir, getMapFileName("frontend-1", PATH_EXACT_MAP))
	require.NoError(t, os.WriteFile(staleFilePath, []byte("key value\n"), 0o644))

	require.NoError(t, flatStorage.DeleteMapsDirectoryForFrontend("frontend-1"))

	require.NoFileExists(t, staleFilePath)
}

func TestFlatRemoveOrphanMapsDirectories(t *testing.T) {
	logger := slog.Default()
	flatStorage := NewMapsStorage(logger, t.TempDir(), StructureTypeMapsFlat)

	referencedStates := createMapsForFrontend(flatStorage, "frontend-1")
	orphanStates := createMapsForFrontend(flatStorage, "orphan-1")

	for _, state := range referencedStates {
		require.NoError(t, state.WriteOnDiskIfChanged())
	}
	for _, state := range orphanStates {
		require.NoError(t, state.WriteOnDiskIfChanged())
	}

	require.NoError(t, flatStorage.RemoveOrphanMapsDirectories([]string{"frontend-1"}))

	for _, state := range referencedStates {
		require.FileExists(t, state.Path.FullPath())
	}
	for _, state := range orphanStates {
		require.NoFileExists(t, state.Path.FullPath())
	}

	require.Contains(t, flatStorage.GetMaps(), "frontend-1")
	require.NotContains(t, flatStorage.GetMaps(), "orphan-1")
}

func TestFlatRemoveOrphanMapsDirectoriesWithoutMapsBaseDir(t *testing.T) {
	flatStorage := NewMapsStorage(slog.Default(), filepath.Join(t.TempDir(), "absent"), StructureTypeMapsFlat)

	require.NoError(t, flatStorage.RemoveOrphanMapsDirectories([]string{"frontend-1"}))
}

func TestFlatRemoveOrphanMapsDirectoriesKeepsForeignFiles(t *testing.T) {
	baseDir := t.TempDir()
	flatStorage := NewMapsStorage(slog.Default(), baseDir, StructureTypeMapsFlat)

	orphanState := flatStorage.GetPathExactMapFile("orphan-1")
	require.NoError(t, orphanState.WriteOnDiskIfChanged())

	foreignFilePath := filepath.Join(baseDir, "README")
	require.NoError(t, os.WriteFile(foreignFilePath, []byte("not a map"), 0o644))

	require.NoError(t, flatStorage.RemoveOrphanMapsDirectories([]string{"frontend-1"}))

	require.NoFileExists(t, orphanState.Path.FullPath())
	require.FileExists(t, foreignFilePath)
}

func TestFrontendNameFromMapFileName(t *testing.T) {
	tests := []struct {
		name         string
		fileName     string
		wantFrontend string
		wantOk       bool
	}{
		{
			name:         "path map",
			fileName:     "hug_http_31080_path_exact.map",
			wantFrontend: "hug_http_31080",
			wantOk:       true,
		},
		{
			name:         "listener route map",
			fileName:     "hug_https_31443_listener_route_exact_match.map",
			wantFrontend: "hug_https_31443",
			wantOk:       true,
		},
		{
			name:         "tcp route map",
			fileName:     "hug_http_31080_tcp_route.map",
			wantFrontend: "hug_http_31080",
			wantOk:       true,
		},
		{
			name:         "frontend name containing a map type",
			fileName:     "hug_http_listener_route_exact_match_sni.map",
			wantFrontend: "hug_http_listener_route_exact_match",
			wantOk:       true,
		},
		{
			name:     "not a map file",
			fileName: "README",
			wantOk:   false,
		},
		{
			name:     "map extension without a map type",
			fileName: "hug_http_31080.map",
			wantOk:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frontendName, ok := frontendNameFromMapFileName(tt.fileName)
			require.Equal(t, tt.wantOk, ok)
			require.Equal(t, tt.wantFrontend, frontendName)
		})
	}
}

func createMapsForFrontend(storage MapsStorage, frontendName string) []*maps.MapFileState {
	res := []*maps.MapFileState{}
	res = append(res, storage.GetListenerExactMatchMapFile(frontendName))
	res = append(res, storage.GetListenerWildcardMatchMapFile(frontendName))
	res = append(res, storage.GetListenerRouteExactMatchMapFile(frontendName))
	res = append(res, storage.GetListenerRouteWildcardMatchMapFile(frontendName))
	res = append(res, storage.GetPathExactMapFile(frontendName))
	res = append(res, storage.GetPathPrefixMapFile(frontendName))
	res = append(res, storage.GetPathRegexMapFile(frontendName))
	res = append(res, storage.GetSniMapFile(frontendName))
	res = append(res, storage.GetTCPRouteMapFile(frontendName))

	return res
}
