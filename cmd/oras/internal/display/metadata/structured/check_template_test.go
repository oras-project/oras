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
	"bytes"
	"testing"

	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/output"
)

func TestCheckHandler_Render_template(t *testing.T) {
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(buf, output.TemplateEncoder("{{.ok}} {{.complete}} {{(index .artifacts 0).verified}}"))
	result := model.NewCheckResult()
	result.Verified = 3
	if err := handler.OnChecked(&model.Check{Complete: true, Artifacts: []model.CheckedArtifact{{CheckResult: result}}}); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if got, want := buf.String(), "false true 3"; got != want {
		t.Errorf("Render() = %q, want %q", got, want)
	}
}

func TestCheckHandler_Render_invalidTemplate(t *testing.T) {
	handler := NewCheckHandler(&bytes.Buffer{}, output.TemplateEncoder("{{.ok"))
	if err := handler.OnChecked(&model.Check{}); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err == nil {
		t.Error("Render() error = nil, want an error for an unparsable template")
	}
}
