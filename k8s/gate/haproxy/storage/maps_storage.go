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
	"errors"
	"log/slog"
	"os"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
)

var (
	_ MapsStorage     = &mapsStorage{}
	_ MapsMaintenance = &mapsStorage{}
)

// mapsStorage stores map files for every frontend. The on-disk layout is
// delegated to layout; everything else is shared by all layouts.
type mapsStorage struct {
	layout   mapFileLayout
	logger   *slog.Logger
	mapFiles map[string]map[string]*maps.MapFileState // bucket -> map file name -> state
	baseDir  string
}

func newMapsStorageWithLayout(logger *slog.Logger, baseDir string, layout mapFileLayout) *mapsStorage {
	return &mapsStorage{
		logger:   logger,
		baseDir:  baseDir,
		layout:   layout,
		mapFiles: map[string]map[string]*maps.MapFileState{},
	}
}

func (m *mapsStorage) GetListenerExactMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_EXACT_MATCH, true)
}

func (m *mapsStorage) GetListenerWildcardMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_WILDCARD_MATCH, true)
}

func (m *mapsStorage) GetListenerRouteExactMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_ROUTE_EXACT_MATCH, true)
}

func (m *mapsStorage) GetListenerRouteWildcardMatchMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, MAP_LISTENER_ROUTE_WILDCARD_MATCH, true)
}

func (m *mapsStorage) GetPathExactMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, PATH_EXACT_MAP, false)
}

func (m *mapsStorage) GetPathPrefixMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, PATH_PREFIX_MAP, false)
}

func (m *mapsStorage) GetPathRegexMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, PATH_REGEX_MAP, false)
}

func (m *mapsStorage) GetSniMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, SNI_MAP, false)
}

func (m *mapsStorage) GetTCPRouteMapFile(frontendName string) *maps.MapFileState {
	return m.getOrCreateMapFile(frontendName, TCP_ROUTE_MAP, false)
}

func (m *mapsStorage) getOrCreateMapFile(frontendName string, mapType string, plainValues bool) *maps.MapFileState {
	bucket, path := m.layout.fileFor(frontendName, mapType)

	mapFilesInBucket := m.mapFiles[bucket]
	if mapFilesInBucket == nil {
		mapFilesInBucket = map[string]*maps.MapFileState{}
		m.mapFiles[bucket] = mapFilesInBucket
	}

	mapFile := mapFilesInBucket[path.FileName]
	if mapFile == nil {
		mapFile = maps.NewMapFileState(path.Dir, path.FileName, m.logger)
		mapFile.PlainValues = plainValues
		mapFilesInBucket[path.FileName] = mapFile
	}
	return mapFile
}

func (m *mapsStorage) GetMaps() map[string]map[string]*maps.MapFileState {
	return m.mapFiles
}

func (m *mapsStorage) MapFilePath(frontendName, fileName string) string {
	return m.layout.pathForFile(frontendName, fileName)
}

func (m *mapsStorage) MapPathPrefix(frontendName string) string {
	return m.layout.pathPrefix(frontendName)
}

func (m *mapsStorage) ProcessMapFiles() {
	for _, mapFilesInBucket := range m.mapFiles {
		for _, mapFile := range mapFilesInBucket {
			mapFile.ProcessMapFiles()
		}
	}
}

// DeleteMapsDirectoryForFrontend removes every map file of a frontend.
//
// It is idempotent: a frontend that never had a map file, or whose files were
// already removed, is simply absent. Callers retry a failed removal, and a
// deleted frontend may be replayed, so an absent file is not an error.
func (m *mapsStorage) DeleteMapsDirectoryForFrontend(frontendName string) error {
	// Remove from disk before dropping the in-memory state: dropping it first
	// makes a filesystem failure unrecoverable, since the entry is gone and the
	// removal is never retried.
	if err := m.layout.removeFrontend(frontendName); err != nil {
		return err
	}

	delete(m.mapFiles, m.layout.bucket(frontendName))

	return nil
}

// RemoveOrphanMapsDirectories removes the map files of every frontend the
// configuration does not declare, and leaves the others untouched.
//
// It is called once at startup, with the frontends of the configuration loaded
// from disk.
//
// The parameter is what to keep, not what to remove: every frontend it names is
// left in place. It is the frontends the configuration declares, which is not
// the same set as the frontends the cluster declares: a frontend that no
// resource owns any more is still declared by the file HAProxy is started with,
// so its map files are still read, and it is the deletion of that frontend —
// once committed — that removes its files. An orphan here is a frontend absent
// from the configuration altogether: the leftover of a removal that did not
// complete (a crash between the commit and the removal, or a filesystem error
// on a removal that was never retried).
//
// A frontend's in-memory state is dropped only when all of its files are gone,
// so a partial removal does not hide what is left behind.
func (m *mapsStorage) RemoveOrphanMapsDirectories(referencedFrontends []string) error {
	referenced := make(map[string]struct{}, len(referencedFrontends))
	for _, frontendName := range referencedFrontends {
		referenced[frontendName] = struct{}{}
	}

	entries, err := os.ReadDir(m.baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			// No map file was ever written.
			return nil
		}
		return err
	}

	orphans := make(map[string]struct{})
	for _, entry := range entries {
		frontendName, ok := m.layout.ownerOf(entry)
		if !ok {
			continue
		}
		if _, ok := referenced[frontendName]; ok {
			continue
		}
		orphans[frontendName] = struct{}{}
	}

	var removalErrors []error
	for frontendName := range orphans {
		if err := m.layout.removeFrontend(frontendName); err != nil {
			removalErrors = append(removalErrors, err)
			continue
		}
		delete(m.mapFiles, m.layout.bucket(frontendName))
	}

	return errors.Join(removalErrors...)
}
