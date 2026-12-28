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
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
)

// mapFileLayout is the only thing that differs between the map storage layouts:
// where a frontend's map files live, which directory entry belongs to which
// frontend, and how a frontend's files are removed.
type mapFileLayout interface {
	// fileFor returns the in-memory bucket key and the on-disk path of a map file.
	fileFor(frontendName, mapType string) (bucket string, path futils.FilePath)
	// bucket returns the in-memory key of a frontend.
	bucket(frontendName string) string
	// pathForFile is fileFor for an already-named file, used to resolve a
	// logical map key back to its on-disk path.
	pathForFile(frontendName, fileName string) string
	// logicalPath resolves a logical nested map file path
	// (<frontend>/<file>) to this layout's physical path.
	logicalPath(frontendName, fileName string) string
	// pathPrefix returns the prefix Lua routing concatenates map names with.
	pathPrefix(frontendName string) string
	// ownerOf reports which frontend a base-directory entry belongs to.
	ownerOf(entry fs.DirEntry) (frontendName string, ok bool)
	// removeFrontend removes every on-disk map file of a frontend.
	removeFrontend(frontendName string) error
}

// nestedLayout stores a frontend's map files in its own directory:
// <base>/<frontend>/<map-type>.map
type nestedLayout struct {
	logger  *slog.Logger
	baseDir string
}

func (l *nestedLayout) fileFor(frontendName, mapType string) (string, futils.FilePath) {
	bucket := filepath.Join(l.baseDir, frontendName)
	return bucket, futils.FilePath{Dir: bucket, FileName: mapType + ".map"}
}

func (l *nestedLayout) bucket(frontendName string) string {
	return filepath.Join(l.baseDir, frontendName)
}

func (l *nestedLayout) pathForFile(frontendName, fileName string) string {
	return filepath.Join(l.baseDir, frontendName, fileName)
}

func (l *nestedLayout) logicalPath(frontendName, fileName string) string {
	return filepath.Join(l.baseDir, frontendName, fileName)
}

func (l *nestedLayout) pathPrefix(frontendName string) string {
	return filepath.Join(l.baseDir, frontendName) + string(filepath.Separator)
}

func (*nestedLayout) ownerOf(entry fs.DirEntry) (string, bool) {
	if !entry.IsDir() {
		return "", false
	}
	return entry.Name(), true
}

func (l *nestedLayout) removeFrontend(frontendName string) error {
	dir := filepath.Join(l.baseDir, frontendName)
	if err := os.RemoveAll(dir); err != nil {
		l.logger.LogAttrs(
			context.Background(), slog.LevelWarn,
			"failed to remove maps directory",
			slog.String("dir", dir),
			slog.Any("error", err),
		)
		return err
	}
	return nil
}

// flatLayout stores every map file directly in the base directory:
// <base>/<frontend>_<map-type>.map
type flatLayout struct {
	logger  *slog.Logger
	baseDir string
}

func (l *flatLayout) fileFor(frontendName, mapType string) (string, futils.FilePath) {
	return frontendName, futils.FilePath{
		Dir:      l.baseDir,
		FileName: getMapFileName(frontendName, mapType),
	}
}

func (*flatLayout) bucket(frontendName string) string {
	return frontendName
}

func (l *flatLayout) pathForFile(_, fileName string) string {
	return filepath.Join(l.baseDir, fileName)
}

func (l *flatLayout) logicalPath(frontendName, fileName string) string {
	mapType := strings.TrimSuffix(fileName, ".map")
	return filepath.Join(l.baseDir, getMapFileName(frontendName, mapType))
}

func (l *flatLayout) pathPrefix(frontendName string) string {
	return filepath.Join(l.baseDir, frontendName) + "_"
}

func (*flatLayout) ownerOf(entry fs.DirEntry) (string, bool) {
	if entry.IsDir() {
		return "", false
	}
	return frontendNameFromMapFileName(entry.Name())
}

func (l *flatLayout) removeFrontend(frontendName string) error {
	var removalErrors []error
	for _, mapType := range MapFilesTypes {
		filePath := filepath.Join(l.baseDir, getMapFileName(frontendName, mapType))
		if err := os.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			l.logger.LogAttrs(
				context.Background(), slog.LevelWarn,
				"failed to remove map file",
				slog.String("file", filePath),
				slog.Any("error", err),
			)
			removalErrors = append(removalErrors, err)
		}
	}
	return errors.Join(removalErrors...)
}

// mapFileSuffixes holds the "_<map-type>.map" suffix of every flat map file
// name. It is derived once from MapFilesTypes: ownerOf tests each directory
// entry against all of them. No suffix is a suffix of another, so the match is
// unambiguous.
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

func getMapFileName(frontendName string, mapType string) string {
	return frontendName + "_" + mapType + ".map"
}
