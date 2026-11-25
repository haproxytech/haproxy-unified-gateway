package storage

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
)

var _ MapsStorage = &FlatMapsStorage{}

// FlatMapsStorage stores map files organized in a flat structure. All map files are stored in MapsBaseDir.
// Map files are named after the frontend name and map type: frontendName_mapType.map (eg. hug_http_31080_listener_exact_match.map)
type FlatMapsStorage struct {
	logger *slog.Logger

	// mapFiles stores map files by frontend name and map file name (cf getMapFileName)
	// eg mapFiles = map[string]map[string]*maps.MapFileState{
	//			"hug_http_31080": {
	//				"hug_http_31080_listener_exact_match.map": &maps.MapFileState{},
	//				"hug_http_31080_listener_wildcard_match.map": &maps.MapFileState{},
	//			},
	//		}
	mapFiles    map[string]map[string]*maps.MapFileState
	MapsBaseDir string
}

func NewFlatMapsStorage(logger *slog.Logger, mapsBaseDir string) MapsStorage {
	return &FlatMapsStorage{
		logger:      logger,
		MapsBaseDir: mapsBaseDir,
		mapFiles:    map[string]map[string]*maps.MapFileState{},
	}
}

func (m *FlatMapsStorage) GetListenerExactMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_EXACT_MATCH, true)
}

func (m *FlatMapsStorage) GetListenerWildcardMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_WILDCARD_MATCH, true)
}

func (m *FlatMapsStorage) GetListenerRouteExactMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_ROUTE_EXACT_MATCH, true)
}

func (m *FlatMapsStorage) GetListenerRouteWildcardMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_ROUTE_WILDCARD_MATCH, true)
}

func (m *FlatMapsStorage) GetPathExactMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, PATH_EXACT_MAP, false)
}

func (m *FlatMapsStorage) GetPathPrefixMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, PATH_PREFIX_MAP, false)
}

func (m *FlatMapsStorage) GetPathRegexMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, PATH_REGEX_MAP, false)
}

func (m *FlatMapsStorage) GetSniMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, SNI_MAP, false)
}

// DeleteMapsDirectoryForFrontend removes every map file of a frontend.
//
// The files are derived from the frontend name and the known map types, not from
// the in-memory state: a frontend this process did not write during its lifetime
// (one the configuration loaded at startup declares, for instance) still has its
// files on disk, and its deletion has to remove them. It is idempotent: a file
// that is already absent is not an error, so a failed removal can be retried.
func (m *FlatMapsStorage) DeleteMapsDirectoryForFrontend(frontendName string) error {
	for _, mapFileType := range MapFilesTypes {
		filePath := filepath.Join(m.MapsBaseDir, getMapFileName(frontendName, mapFileType))
		if err := os.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	delete(m.mapFiles, frontendName)

	return nil
}

// RemoveOrphanMapsDirectories removes the map files of every frontend the
// configuration does not declare, and leaves the others untouched.
//
// Unlike MapsStorageDefault, the flat layout has no per-frontend directory: the
// map files of a frontend are the <frontend>_<map-type>.map entries of
// MapsBaseDir. The directory is scanned once and each entry's frontend is
// derived from its name: there is no per-frontend stat or glob, so the
// filesystem work is one scan plus one unlink per orphan file, whatever the
// number of referenced frontends. Entries that do not follow the map file
// naming scheme are left alone.
//
// It is called once at startup, with the frontends of the configuration loaded
// from disk. The parameter is what to keep, not what to remove; see
// MapsStorageDefault.RemoveOrphanMapsDirectories for why a frontend absent from
// the cluster is still kept as long as the configuration declares it.
func (m *FlatMapsStorage) RemoveOrphanMapsDirectories(referencedFrontends []string) error {
	referenced := make(map[string]struct{}, len(referencedFrontends))
	for _, frontendName := range referencedFrontends {
		referenced[frontendName] = struct{}{}
	}

	entries, err := os.ReadDir(m.MapsBaseDir)
	if err != nil {
		if os.IsNotExist(err) {
			// No map file was ever written.
			return nil
		}
		return err
	}

	var removalErrors []error
	// A frontend owns several map files, and the loop below walks files: one can
	// be removed while another fails. Remember every orphan frontend and whether
	// one of its removals failed; its in-memory state is dropped only when all of
	// them are gone, so a partial removal does not hide the files left behind.
	orphanFrontends := make(map[string]bool) // frontend => at least one removal failed

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		frontendName, ok := frontendNameFromMapFileName(entry.Name())
		if !ok {
			continue
		}
		if _, ok := referenced[frontendName]; ok {
			continue
		}
		if _, seen := orphanFrontends[frontendName]; !seen {
			orphanFrontends[frontendName] = false
		}

		filePath := filepath.Join(m.MapsBaseDir, entry.Name())
		if err := os.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.logger.LogAttrs(
				context.Background(), slog.LevelWarn,
				"failed to remove orphan map file",
				slog.String("file", filePath),
				slog.Any("error", err),
			)
			removalErrors = append(removalErrors, err)
			orphanFrontends[frontendName] = true
		}
	}

	for frontendName, failed := range orphanFrontends {
		if failed {
			continue
		}
		delete(m.mapFiles, frontendName)
	}

	return errors.Join(removalErrors...)
}

// mapFileSuffixes holds the "_<map-type>.map" suffix of every flat map file
// name. It is derived once from MapFilesTypes: RemoveOrphanMapsDirectories
// tests each directory entry against all of them. No suffix is a suffix of
// another, so the match is unambiguous.
var mapFileSuffixes = func() []string {
	suffixes := make([]string, len(MapFilesTypes))
	for i, mapType := range MapFilesTypes {
		suffixes[i] = "_" + mapType + ".map"
	}
	return suffixes
}()

// frontendNameFromMapFileName returns the frontend part of a flat map file name
// (<frontend>_<map-type>.map), and false when the name is not a map file this
// storage manages.
func frontendNameFromMapFileName(fileName string) (string, bool) {
	for _, suffix := range mapFileSuffixes {
		if frontendName, ok := strings.CutSuffix(fileName, suffix); ok {
			return frontendName, true
		}
	}
	return "", false
}

func (m *FlatMapsStorage) GetTCPRouteMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, TCP_ROUTE_MAP, false)
}

func (m *FlatMapsStorage) GetMaps() map[string]map[string]*maps.MapFileState {
	return m.mapFiles
}

func (m *FlatMapsStorage) ProcessMapFiles() {
	for _, mapFilesInDir := range m.mapFiles {
		for _, mapFileState := range mapFilesInDir {
			mapFileState.ProcessMapFiles()
		}
	}
}

func (m *FlatMapsStorage) getMapFile(frontendName string, mapName string) *maps.MapFileState {
	mapFilesInDir := m.mapFiles[frontendName]
	if mapFilesInDir == nil {
		return nil
	}
	return mapFilesInDir[getMapFileName(frontendName, mapName)]
}

func (m *FlatMapsStorage) getOrCreateMapFile(frontendName string, mapName string, plainValues bool) *maps.MapFileState {
	mapFileName := getMapFileName(frontendName, mapName)

	mapFilesInDir := m.mapFiles[frontendName]
	if mapFilesInDir == nil {
		mapFilesInDir = map[string]*maps.MapFileState{}
		m.mapFiles[frontendName] = mapFilesInDir
	}

	mapFile := mapFilesInDir[mapFileName]
	if mapFile == nil {
		mapFile = maps.NewMapFileState(m.MapsBaseDir, mapFileName, m.logger)
		mapFile.PlainValues = plainValues
		m.mapFiles[frontendName][mapFileName] = mapFile
	}
	return mapFile
}

func getMapFileName(frontendName string, mapType string) string {
	return frontendName + "_" + mapType + ".map"
}
