//
// Copyright 2025 HAProxy Technologies LLC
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

package utils // revive:disable:var-naming

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer" // Standard Kubernetes scheme
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"
)

type RuntimeYamlParams struct {
	Ctx               context.Context
	CrtlruntimeClient ctrlruntimeclient.Client
	PortMap           map[int]int // template port → actual port; applied to YAML before parse
	Dir               string
	Namespace         string
	ManifestNames     []string
	WaitForResult     bool // Flag to wait for object to be created/deleted
}

const (
	timeout  = time.Second * 10
	interval = time.Second * 1
)

// sortedKeys returns the keys of m in ascending order.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// manifestFileList lists the manifests a fixture directory applies, including
// the version-specific ones under gwapi_specific/<GWAPI_VERSION>.
func manifestFileList(dir string) (map[string]string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	gwAPIVersion := os.Getenv("GWAPI_VERSION")
	var filesSpecific []os.DirEntry
	if gwAPIVersion != "" {
		gwAPIVersion = "v" + gwAPIVersion
		var errSpec error
		filesSpecific, errSpec = os.ReadDir(path.Join(dir, "gwapi_specific", gwAPIVersion))
		if errSpec != nil {
			_, pathError := errors.AsType[*fs.PathError](errSpec)
			if !pathError {
				return nil, errSpec
			}
		}
	}
	fileList := map[string]string{}
	for _, filePath := range files {
		if filePath.IsDir() {
			continue // Skip directories
		}
		fullPath := filepath.Join(dir, filePath.Name())
		fileList[filePath.Name()] = fullPath
	}
	for _, filePath := range filesSpecific {
		if filePath.IsDir() {
			continue // Skip directories
		}
		fullPathValue := filepath.Join(dir, "gwapi_specific", gwAPIVersion, filePath.Name())
		fileList[filePath.Name()] = fullPathValue
	}
	return fileList, nil
}

// ManifestDeclaresAnyKind reports whether the manifests in dir include an object
// of one of the given kinds. When manifestNames is non-empty, only those files
// are considered.
func ManifestDeclaresAnyKind(dir string, manifestNames []string, kinds ...string) (bool, error) {
	fileList, err := manifestFileList(dir)
	if err != nil {
		return false, err
	}
	wanted := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		wanted[kind] = struct{}{}
	}
	names := make(map[string]struct{}, len(manifestNames))
	for _, name := range manifestNames {
		names[name] = struct{}{}
	}

	for name, filePath := range fileList {
		if len(names) > 0 {
			if _, ok := names[name]; !ok {
				continue
			}
		}
		content, err := os.ReadFile(filePath)
		if err != nil {
			return false, err
		}
		for doc := range bytes.SplitSeq(content, []byte("\n---\n")) {
			var typeMeta metav1.TypeMeta
			if err := yaml.Unmarshal(doc, &typeMeta); err != nil {
				return false, err
			}
			if _, ok := wanted[typeMeta.Kind]; ok {
				return true, nil
			}
		}
	}
	return false, nil
}

// CreateRuntimeObjectsFromYAMLFiles reads YAML files, decodes them into Kubernetes objects,
// and creates them using the provided client.
// It handles multi-document YAML files (separated by "---").
func CreateRuntimeObjectsFromYAMLFiles(params RuntimeYamlParams) error {
	logger := log.FromContext(params.Ctx)

	fileList, err := manifestFileList(params.Dir)
	if err != nil {
		return err
	}

	mnames := map[string]struct{}{}
	for _, manifest := range params.ManifestNames {
		mnames[manifest] = struct{}{}
	}

	// Apply manifests in a deterministic (sorted) order. Map iteration is random,
	// which makes the resource creation order non-deterministic; that in turn makes
	// creationTimestamp-based tie-breaking (e.g. the listener conflict "oldest-wins"
	// resolution) depend on run speed, so the same fixtures can yield different
	// winners between a fast run and a slow (debug) one.
	for _, fileName := range sortedKeys(fileList) {
		filePath := fileList[fileName]
		// if ManifestNames is not empty, then consider only those ones
		if len(mnames) > 0 {
			if _, ok := mnames[fileName]; !ok {
				continue
			}
		}

		logger.Info("Processing file", "path", fileName)

		manifestData, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		manifestData = SubstitutePortsInContent(manifestData, params.PortMap)
		manifests := bytes.SplitSeq(manifestData, []byte("\n---\n"))

		for manifest := range manifests {
			obj, gvk, err := RuntimeFromBytes(params.CrtlruntimeClient, manifest)
			if err != nil {
				return err
			}

			clientObj, ok := obj.(ctrlruntimeclient.Object)
			if !ok {
				err := fmt.Errorf("decoded object from embedded file is not a client.Object: %T (GVK: %s)", obj, gvk.String())
				logger.Error(err, "Type assertion failed", "path", filePath)
				return err
			}
			clientObj.SetNamespace(params.Namespace)
			err = CreateRuntimeObject(params.Ctx, params.CrtlruntimeClient, clientObj, params.WaitForResult)
			if err != nil {
				logger.Error(err, "Failed to create object in cluster", "details", ctrlruntimeclient.ObjectKeyFromObject(clientObj))
				return fmt.Errorf("failed to create object %s: %w", ctrlruntimeclient.ObjectKeyFromObject(clientObj), err)
			}
		}
	}
	return nil
}

//revive:disable
func CreateRuntimeObject(ctx context.Context, client ctrlruntimeclient.Client, obj ctrlruntimeclient.Object, waitForResult bool) error {
	//revive:enable
	logger := log.FromContext(ctx)
	var err error

	if err = client.Create(ctx, obj); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// The object already exists, so we'll try to update it.
			// This is useful in tests where we might re-apply the same manifest.
			logger.Info("Object already exists, trying to update", "details", ctrlruntimeclient.ObjectKeyFromObject(obj))
			existingObj, ok := obj.DeepCopyObject().(ctrlruntimeclient.Object)
			if !ok {
				return fmt.Errorf("failed to copy object %s", ctrlruntimeclient.ObjectKeyFromObject(obj))
			}
			if getErr := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), existingObj); getErr != nil {
				return fmt.Errorf("failed to get existing object for update %s: %w", ctrlruntimeclient.ObjectKeyFromObject(obj), getErr)
			}
			obj.SetResourceVersion(existingObj.GetResourceVersion())
			if updateErr := client.Update(ctx, obj); updateErr != nil {
				return fmt.Errorf("failed to update object %s: %w", ctrlruntimeclient.ObjectKeyFromObject(obj), updateErr)
			}
			return nil
		}
		logger.Error(err, "Failed to create object in cluster", "details", ctrlruntimeclient.ObjectKeyFromObject(obj))
		return fmt.Errorf("failed to create object %s: %w", ctrlruntimeclient.ObjectKeyFromObject(obj), err)
	}

	if waitForResult {
		gotObj, ok := obj.DeepCopyObject().(ctrlruntimeclient.Object)
		if !ok {
			return fmt.Errorf("failed to copy object %s", ctrlruntimeclient.ObjectKeyFromObject(obj))
		}
		errW := WaitFor(ctx, interval, timeout, func() bool {
			err := client.Get(
				ctx,
				ctrlruntimeclient.ObjectKeyFromObject(obj), gotObj,
			)
			return !apierrors.IsNotFound(err)
		})
		if !errW {
			return fmt.Errorf("error waiting for the object to be created: [%s]/[%s]", ctrlruntimeclient.ObjectKeyFromObject(obj), obj.GetObjectKind().GroupVersionKind().Kind)
		}
	}

	return nil
}

//revive:disable
func DeleteRuntimeObject(ctx context.Context, client ctrlruntimeclient.Client, obj ctrlruntimeclient.Object, waitForResult bool) error {
	//revive:enable
	logger := log.FromContext(ctx)

	if err := client.Delete(ctx, obj); err != nil {
		logger.Error(err, "failed to delete object in cluster", "details", ctrlruntimeclient.ObjectKeyFromObject(obj))
		return fmt.Errorf("failed to delete object %s: %w", ctrlruntimeclient.ObjectKeyFromObject(obj), err)
	}

	if waitForResult {
		gotObj, ok := obj.DeepCopyObject().(ctrlruntimeclient.Object)
		if !ok {
			return fmt.Errorf("failed to copy object %s", ctrlruntimeclient.ObjectKeyFromObject(obj))
		}
		errW := WaitFor(ctx, interval, timeout, func() bool {
			err := client.Get(
				ctx,
				ctrlruntimeclient.ObjectKeyFromObject(obj), gotObj,
			)
			return apierrors.IsNotFound(err) || gotObj.GetDeletionTimestamp() != nil
		})
		if !errW {
			return fmt.Errorf("error waiting for the object to be deleted: %s/%s", ctrlruntimeclient.ObjectKeyFromObject(gotObj), gotObj.GetObjectKind().GroupVersionKind().Kind)
		}
	}
	return nil
}

func DeleteRuntimeObjectsFromYAMLFiles(params RuntimeYamlParams) error {
	logger := log.FromContext(params.Ctx)

	fileList, err := manifestFileList(params.Dir)
	if err != nil {
		return err
	}

	mnames := map[string]struct{}{}
	for _, manifest := range params.ManifestNames {
		mnames[manifest] = struct{}{}
	}

	for fileName, filePath := range fileList {
		// if ManifestNames is not empty, then consider only those ones
		if len(mnames) > 0 {
			if _, ok := mnames[fileName]; !ok {
				continue
			}
		}

		logger.Info("Processing file", "path", filePath)

		manifestData, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		manifestData = SubstitutePortsInContent(manifestData, params.PortMap)
		manifests := bytes.SplitSeq(manifestData, []byte("\n---\n"))

		for manifest := range manifests {
			obj, gvk, err := RuntimeFromBytes(params.CrtlruntimeClient, manifest)
			if err != nil {
				return err
			}

			clientObj, ok := obj.(ctrlruntimeclient.Object)
			if !ok {
				err := fmt.Errorf("decoded object from embedded file is not a client.Object: %T (GVK: %s)", obj, gvk.String())
				logger.Error(err, "Type assertion failed", "path", filePath)
				return err
			}
			clientObj.SetNamespace(params.Namespace)
			err = DeleteRuntimeObject(params.Ctx, params.CrtlruntimeClient, clientObj, params.WaitForResult)
			if err != nil {
				logger.Error(err, "Failed to delete object in cluster", "details", ctrlruntimeclient.ObjectKeyFromObject(clientObj))
				return fmt.Errorf("failed to delete object %s: %w", ctrlruntimeclient.ObjectKeyFromObject(clientObj), err)
			}
		}
	}
	return nil
}

// RuntimeFromBytes returns a list of Kubernetes runtime objects from their yaml templates.
func RuntimeFromBytes(ctrlclient ctrlruntimeclient.Client, manifest []byte) (runtime.Object, *schema.GroupVersionKind, error) {
	decode := serializer.NewCodecFactory(ctrlclient.Scheme()).UniversalDeserializer().Decode

	obj, gvk, err := decode(manifest, nil, nil)
	if err != nil {
		return nil, nil, err
	}

	return obj, gvk, nil
}
