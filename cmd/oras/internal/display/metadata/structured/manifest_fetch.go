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

package structured

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/output"
)

// manifestFetchHandler handles structured metadata output for manifest fetch events.
type manifestFetchHandler struct {
	out    io.Writer
	encode output.Encoder
	logger *slog.Logger
}

// NewManifestFetchHandler creates a new handler for manifest fetch events.
// Content that cannot be parsed is reported as null and logged as a warning.
func NewManifestFetchHandler(out io.Writer, encode output.Encoder, logger *slog.Logger) metadata.ManifestFetchHandler {
	return &manifestFetchHandler{
		out:    out,
		encode: encode,
		logger: logger,
	}
}

// OnFetched is called after the manifest fetch is completed.
func (h *manifestFetchHandler) OnFetched(path string, desc ocispec.Descriptor, content []byte) error {
	var manifest map[string]any
	if err := json.Unmarshal(content, &manifest); err != nil {
		h.logger.Warn(fmt.Sprintf("the content of %s cannot be parsed as a JSON object, so it is reported as null: %v", path, err))
		manifest = nil
	}
	return h.encode(h.out, model.NewFetched(path, desc, manifest))
}
