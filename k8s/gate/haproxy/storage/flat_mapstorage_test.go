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
	flatStorage := NewFlatMapsStorage(logger, t.TempDir()).(*FlatMapsStorage) //revive:disable:unchecked-type-assertion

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
	flatStorage := NewFlatMapsStorage(slog.Default(), baseDir).(*FlatMapsStorage) //revive:disable:unchecked-type-assertion

	// Files written by a previous process: on disk, but unknown to this storage
	// instance, as for a frontend of the configuration loaded at startup.
	staleFilePath := filepath.Join(baseDir, getMapFileName("frontend-1", PATH_EXACT_MAP))
	require.NoError(t, os.WriteFile(staleFilePath, []byte("key value\n"), 0o644))

	require.NoError(t, flatStorage.DeleteMapsDirectoryForFrontend("frontend-1"))

	require.NoFileExists(t, staleFilePath)
}

func TestGetMapFile(t *testing.T) {
	logger := slog.Default()
	baseDir := "/tmp/maps"
	mapState1 := maps.NewMapFileState(baseDir, "frontend1_map1.map", logger)
	mapState2 := maps.NewMapFileState(baseDir, "frontend1_map2.map", logger)
	mapState3 := maps.NewMapFileState(baseDir, "frontend2_map1.map", logger)
	storage := FlatMapsStorage{
		logger:      logger,
		MapsBaseDir: baseDir,
		mapFiles: map[string]map[string]*maps.MapFileState{
			"frontend1": {
				"frontend1_map1.map": mapState1,
				"frontend1_map2.map": mapState2,
			},
			"frontend2": {
				"frontend2_map1.map": mapState3,
			},
		},
	}
	originalMap := map[string]map[string]*maps.MapFileState{
		"frontend1": {
			"frontend1_map1.map": mapState1,
			"frontend1_map2.map": mapState2,
		},
		"frontend2": {
			"frontend2_map1.map": mapState3,
		},
	}

	tests := []struct {
		name          string
		frontendName  string
		mapName       string
		expectedState *maps.MapFileState
	}{
		{
			name:          "Existing map file for frontend1 and map1",
			frontendName:  "frontend1",
			mapName:       "map1",
			expectedState: storage.mapFiles["frontend1"]["frontend1_map1.map"],
		},
		{
			name:          "Non-existent map file for frontend1 and map3",
			frontendName:  "frontend1",
			mapName:       "map3",
			expectedState: nil,
		},
		{
			name:          "Non-existent frontend",
			frontendName:  "nonexistent",
			mapName:       "map1",
			expectedState: nil,
		},
		{
			name:          "Non-existent map file for frontend2 and map2",
			frontendName:  "frontend2",
			mapName:       "map2",
			expectedState: nil,
		},
		{
			name:          "Existing map file for frontend2 and map1",
			frontendName:  "frontend2",
			mapName:       "map1",
			expectedState: storage.mapFiles["frontend2"]["frontend2_map1.map"],
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := storage.getMapFile(tt.frontendName, tt.mapName)
			require.Equal(t, tt.expectedState, result)

			// check that storage.mapFiles has not been modified
			require.Equal(t, storage.mapFiles, originalMap)
		})
	}
}

func TestFlatRemoveOrphanMapsDirectories(t *testing.T) {
	logger := slog.Default()
	flatStorage := NewFlatMapsStorage(logger, t.TempDir()).(*FlatMapsStorage) //revive:disable:unchecked-type-assertion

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
	flatStorage := NewFlatMapsStorage(slog.Default(), filepath.Join(t.TempDir(), "absent"))

	require.NoError(t, flatStorage.RemoveOrphanMapsDirectories([]string{"frontend-1"}))
}

func TestFlatRemoveOrphanMapsDirectoriesKeepsForeignFiles(t *testing.T) {
	baseDir := t.TempDir()
	flatStorage := NewFlatMapsStorage(slog.Default(), baseDir).(*FlatMapsStorage) //revive:disable:unchecked-type-assertion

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

func createMapsForFrontend(flatStorage *FlatMapsStorage, frontendName string) []*maps.MapFileState {
	res := []*maps.MapFileState{}
	res = append(res, flatStorage.GetListenerExactMatchMapFile(frontendName))
	res = append(res, flatStorage.GetListenerWildcardMatchMapFile(frontendName))
	res = append(res, flatStorage.GetListenerRouteExactMatchMapFile(frontendName))
	res = append(res, flatStorage.GetListenerRouteWildcardMatchMapFile(frontendName))
	res = append(res, flatStorage.GetPathExactMapFile(frontendName))
	res = append(res, flatStorage.GetPathPrefixMapFile(frontendName))
	res = append(res, flatStorage.GetPathRegexMapFile(frontendName))
	res = append(res, flatStorage.GetSniMapFile(frontendName))
	res = append(res, flatStorage.GetTCPRouteMapFile(frontendName))

	return res
}
