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

package text

import (
	"bytes"
	"testing"
	"time"

	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/output"
)

func TestCheckHandler_Render(t *testing.T) {
	result := model.NewCheckResult()
	result.Verified = 2
	result.Skipped = 1
	result.Failures = []model.CheckFinding{{Class: model.CheckClassCorrupt, Message: "mismatched digest", MediaType: "application/vnd.test", Digest: "sha256:aa"}}
	result.Warnings = []model.CheckFinding{{Class: model.CheckClassMissing, Message: "not found", Digest: "sha256:bb"}}
	unreferenced := 2
	layout := &model.CheckedLayout{
		Path:         "layout",
		CheckResult:  result,
		Problems:     []model.CheckFinding{{Class: model.CheckClassInvalid, Message: "bad file", Path: "oci-layout"}},
		Leftovers:    []model.CheckLeftover{{Path: "blobs/sha256/x.tmp", Modified: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}},
		Unreferenced: &unreferenced,
	}
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(output.NewPrinter(buf, buf))
	if err := handler.OnChecked(&model.Check{Complete: true, Artifacts: []model.CheckedArtifact{}, Layout: layout}); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	want := "Checked 3 nodes: 2 verified, 1 failed\n" +
		"Corrupt: application/vnd.test sha256:aa: mismatched digest\n" +
		"Layout problems: 1\n" +
		"Invalid: oci-layout: bad file\n" +
		"Warning: the subject sha256:bb is not in the target, which the OCI image spec allows\n" +
		"Not checked: 1 foreign layers, which are not stored in the target\n" +
		"Note: blobs/sha256/x.tmp is a leftover from an interrupted write (modified 2026-01-02T03:04:05Z)\n" +
		"Note: 2 unreferenced blobs are not reachable from any tag (reliable only when nothing is writing to the layout)\n"
	if got := buf.String(); got != want {
		t.Errorf("Render() =\n%s\nwant\n%s", got, want)
	}
}

func TestCheckHandler_Render_severalArtifacts(t *testing.T) {
	passed := model.NewCheckResult()
	passed.OK = true
	passed.Verified = 2
	failed := model.NewCheckResult()
	failed.Verified = 1
	failed.Failures = []model.CheckFinding{{Class: model.CheckClassMissing, Message: "not found", Digest: "sha256:aa"}}
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(output.NewPrinter(buf, buf))
	result := &model.Check{
		Complete: true,
		Artifacts: []model.CheckedArtifact{
			{Reference: "example@sha256:bb", Tags: []string{"v1", "v3"}, CheckResult: passed},
			{Reference: "example:missing", Tags: []string{"missing"}, CheckResult: failed},
		},
	}
	if err := handler.OnChecked(result); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	want := "v1, v3\n" +
		"Checked 2 nodes: 2 verified, 0 failed\n" +
		"missing\n" +
		"Checked 2 nodes: 1 verified, 1 failed\n" +
		"Missing: sha256:aa: not found\n"
	if got := buf.String(); got != want {
		t.Errorf("Render() =\n%s\nwant\n%s", got, want)
	}
}

func TestCheckHandler_Render_referrers(t *testing.T) {
	result := model.NewCheckResult()
	result.OK = true
	result.Verified = 4
	n := 2
	result.Referrers = &n
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(output.NewPrinter(buf, buf))
	if err := handler.OnChecked(&model.Check{Complete: true, Artifacts: []model.CheckedArtifact{{Tags: []string{"v1"}, CheckResult: result}}}); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	want := "Checked 4 nodes: 4 verified, 0 failed\nReferrers: 2\n"
	if got := buf.String(); got != want {
		t.Errorf("Render() =\n%s\nwant\n%s", got, want)
	}
}

func TestCheckHandler_Render_platformNote(t *testing.T) {
	result := model.NewCheckResult()
	result.OK = true
	result.Verified = 3
	n := 1
	result.Referrers = &n
	result.Notes = []string{"1 referrer of the multi-platform index is not checked with --platform"}
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(output.NewPrinter(buf, buf))
	if err := handler.OnChecked(&model.Check{Complete: true, Artifacts: []model.CheckedArtifact{{Tags: []string{"v1"}, CheckResult: result}}}); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	want := "Checked 3 nodes: 3 verified, 0 failed\nReferrers: 1\nNote: 1 referrer of the multi-platform index is not checked with --platform\n"
	if got := buf.String(); got != want {
		t.Errorf("Render() =\n%s\nwant\n%s", got, want)
	}
}

func TestCheckHandler_Render_incomplete(t *testing.T) {
	buf := &bytes.Buffer{}
	handler := NewCheckHandler(output.NewPrinter(buf, buf))
	if err := handler.OnChecked(&model.Check{Artifacts: []model.CheckedArtifact{{CheckResult: model.NewCheckResult()}}}); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("an incomplete check printed %q, want nothing", buf.String())
	}
}
