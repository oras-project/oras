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

package status

import (
	"testing"

	"github.com/oras-project/oras-go/v3"
)

var (
	_ TargetTracker              = noopTargetTracker{}
	_ CopyGraphHandler           = noopCopyGraphHandler{}
	_ FileLoadHandler            = noopFileLoadHandler{}
	_ NodeHandler                = noopNodeHandler{}
	_ ManifestPushHandler        = noopManifestPushHandler{}
	_ ManifestIndexUpdateHandler = noopManifestIndexHandler{}
	_ BlobUploadHandler          = noopBlobUploadHandler{}
	_ CheckHandler               = noopCheckHandler{}
)

// ApplyTo sets OnMounted for any handler that has the method, so the no-op
// types must not add one to DiscardHandler.
func TestDiscardHandler_NoOnMounted(t *testing.T) {
	var opts oras.CopyGraphOptions
	ApplyTo(NewDiscardHandler(), &opts)
	if opts.OnCopySkipped == nil || opts.PreCopy == nil || opts.PostCopy == nil {
		t.Error("ApplyTo() left a copy callback unset")
	}
	if opts.OnMounted != nil {
		t.Error("ApplyTo() set OnMounted for DiscardHandler")
	}
}
