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
	"encoding/json"
	"testing"

	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/output"
)

func TestCheckHandler_Render(t *testing.T) {
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(buf, output.PrintPrettyJSON)
	result := &model.Check{OK: true, Complete: true, Artifacts: []model.CheckedArtifact{{
		Reference:   "localhost:5000/hello@sha256:abc",
		Tags:        []string{"v1"},
		Digest:      "sha256:abc",
		CheckResult: model.NewCheckResult(),
	}}}
	if err := handler.OnChecked(result); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("Render() wrote invalid JSON: %v", err)
	}
	artifact := got["artifacts"].([]any)[0].(map[string]any)
	if got["ok"] != true || got["complete"] != true || artifact["tags"].([]any)[0] != "v1" {
		t.Errorf("Render() = %s", buf.String())
	}
	for _, key := range []string{"failures", "warnings"} {
		if list, ok := artifact[key].([]any); !ok || len(list) != 0 {
			t.Errorf("%s = %v, want an empty list", key, artifact[key])
		}
	}
	if _, ok := got["layout"]; ok {
		t.Error("an artifact check has a layout field")
	}
}
