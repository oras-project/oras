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
	"io"

	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/output"
)

// checkHandler handles structured metadata output for check command.
type checkHandler struct {
	out    io.Writer
	encode output.Encoder
	result *model.Check
}

// NewCheckHandler creates a new handler for check command.
func NewCheckHandler(out io.Writer, encode output.Encoder) metadata.CheckHandler {
	return &checkHandler{out: out, encode: encode}
}

// OnChecked implements metadata.CheckHandler.
func (h *checkHandler) OnChecked(result *model.Check) error {
	h.result = result
	return nil
}

// Render implements metadata.CheckHandler.
func (h *checkHandler) Render() error {
	return h.encode(h.out, h.result)
}
