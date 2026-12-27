/*
Copyright The ORAS Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package option

import (
	"fmt"
	"maps"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// AnnotationUpdate option struct for updating the annotations of an existing
// manifest.
type AnnotationUpdate struct {
	Annotation

	// RemovedAnnotations contains the annotation keys to remove
	RemovedAnnotations []string
}

// ApplyFlags applies flags to a command flag set.
func (opts *AnnotationUpdate) ApplyFlags(fs *pflag.FlagSet) {
	opts.Annotation.ApplyFlags(fs)
	fs.StringArrayVar(&opts.RemovedAnnotations, "remove-annotation", nil, "keys of the manifest annotations to remove")
}

// Parse parses the input annotation flags.
func (opts *AnnotationUpdate) Parse(cmd *cobra.Command) error {
	if err := opts.Annotation.Parse(cmd); err != nil {
		return err
	}
	for _, key := range opts.RemovedAnnotations {
		if _, ok := opts.Annotations[AnnotationManifest][key]; ok {
			return fmt.Errorf("annotation %q cannot be both set and removed", key)
		}
	}
	return nil
}

// UpdateAnnotations returns a copy of the annotations with the requested ones
// set and removed. It fails if an annotation to remove does not exist.
func (opts *AnnotationUpdate) UpdateAnnotations(annotations map[string]string) (map[string]string, error) {
	updated := make(map[string]string, len(annotations))
	maps.Copy(updated, annotations)
	for _, key := range opts.RemovedAnnotations {
		if _, ok := annotations[key]; !ok {
			return nil, fmt.Errorf("annotation %q does not exist", key)
		}
		delete(updated, key)
	}
	maps.Copy(updated, opts.Annotations[AnnotationManifest])
	return updated, nil
}
