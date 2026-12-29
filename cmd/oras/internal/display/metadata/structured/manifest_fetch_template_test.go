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
	"log/slog"
	"strings"
	"testing"

	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/logutil/logtest"
)

func TestNewManifestFetchHandler(t *testing.T) {
	if got := NewManifestFetchHandler(&bytes.Buffer{}, output.TemplateEncoder("{{.reference}}"), slog.New(slog.DiscardHandler)); got == nil {
		t.Fatal("NewManifestFetchHandler() returned nil")
	}
}

func TestManifestFetchHandler_OnFetched_template(t *testing.T) {
	buf := &bytes.Buffer{}
	logger, hook := logtest.NewLogger(slog.LevelInfo)
	handler := NewManifestFetchHandler(buf, output.TemplateEncoder("{{.reference}}|{{.content.schemaVersion}}"), logger)

	content := []byte(`{"schemaVersion":2}`)
	if err := handler.OnFetched("localhost:5000/test", testDescriptor, content); err != nil {
		t.Fatalf("OnFetched() error = %v, want nil", err)
	}

	want := "localhost:5000/test@" + testDigest + "|2"
	if got := buf.String(); got != want {
		t.Errorf("OnFetched() = %q, want %q", got, want)
	}
	if n := len(hook.AllEntries()); n != 0 {
		t.Errorf("OnFetched() logged %d entries for valid content, want none", n)
	}
}

func TestManifestFetchHandler_OnFetched_invalidContent(t *testing.T) {
	// Content that is not JSON is not an error: the manifest is reported as
	// null, the descriptor fields are still rendered, and a warning is logged.
	buf := &bytes.Buffer{}
	logger, hook := logtest.NewLogger(slog.LevelInfo)
	handler := NewManifestFetchHandler(buf, output.TemplateEncoder("{{.size}}|{{.content}}"), logger)

	if err := handler.OnFetched("localhost:5000/test", testDescriptor, []byte("not json")); err != nil {
		t.Fatalf("OnFetched() error = %v, want nil for non-JSON content", err)
	}

	want := "100|<no value>"
	if got := buf.String(); got != want {
		t.Errorf("OnFetched() = %q, want %q", got, want)
	}
	entries := hook.AllEntries()
	if len(entries) != 1 {
		t.Fatalf("OnFetched() logged %d entries, want 1 warning", len(entries))
	}
	if entries[0].Level != slog.LevelWarn || !strings.Contains(entries[0].Message, "localhost:5000/test") {
		t.Errorf("OnFetched() logged %q at %s, want a warning naming the reference", entries[0].Message, entries[0].Level)
	}
}

func TestManifestFetchHandler_OnFetched_invalidTemplate(t *testing.T) {
	handler := NewManifestFetchHandler(&bytes.Buffer{}, output.TemplateEncoder("{{.reference"), slog.New(slog.DiscardHandler))
	if err := handler.OnFetched("localhost:5000/test", testDescriptor, []byte(`{}`)); err == nil {
		t.Error("OnFetched() error = nil, want an error for an unparsable template")
	}
}
