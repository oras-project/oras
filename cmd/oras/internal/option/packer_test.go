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
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	oras "github.com/oras-project/oras-go/v3"
	"github.com/spf13/pflag"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

const testContent = `{"$config":{"hello":"world"},"$manifest":{"foo":"bar"},"cake.txt":{"fun":"more cream"}}`

var expectedResult = map[string]map[string]string{"$config": {"hello": "world"}, "$manifest": {"foo": "bar"}, "cake.txt": {"fun": "more cream"}}

func TestPacker_FlagInit(_ *testing.T) {
	var test struct {
		Packer
	}
	ApplyFlags(&test, pflag.NewFlagSet("oras-test", pflag.ExitOnError))
}

func TestPacker_ParseAbsolutePathWarning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.txt")
	opts := Packer{FileRefs: []string{path}}
	err := opts.Parse(nil)
	if !errors.Is(err, errPathValidation) || !strings.Contains(err.Error(), "insecure and not recommended") || !strings.Contains(err.Error(), path) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPacker_ParseParentPath(t *testing.T) {
	for _, path := range []string{"../test.txt", "dir/../../test.txt", "..", "../dir/:application/vnd.test"} {
		opts := Packer{FileRefs: []string{"ok.txt", path}}
		err := opts.Parse(nil)
		if !errors.Is(err, ErrParentPathValidation) || !strings.Contains(err.Error(), "--allow-path-traversal") {
			t.Fatalf("Parse(%q) error = %v, want %v", path, err, ErrParentPathValidation)
		}
		if strings.Contains(err.Error(), "ok.txt") {
			t.Errorf("Parse(%q) error = %v, want only the parent path listed", path, err)
		}

		opts = Packer{FileRefs: []string{path}, PathValidationDisabled: true}
		if err := opts.Parse(nil); err != nil {
			t.Errorf("Parse(%q) with --disable-path-validation error = %v, want nil", path, err)
		}
	}
}

func TestIsParentPath(t *testing.T) {
	tests := map[string]bool{
		"a.txt":                            false,
		"./a.txt":                          false,
		"dir/../a.txt":                     false,
		"..a.txt":                          false,
		"dir/..":                           false,
		"..":                               true,
		"../a.txt":                         true,
		"./../a.txt":                       true,
		"dir/../../a":                      true,
		"../dir/":                          true,
		string(filepath.Separator) + "abs": false,
	}
	for path, want := range tests {
		if got := IsParentPath(path); got != want {
			t.Errorf("IsParentPath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestPacker_Parse_manifestExportPath(t *testing.T) {
	tmpDir := t.TempDir()
	existingFile := filepath.Join(tmpDir, "manifest.json")
	if err := os.WriteFile(existingFile, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{"not set", "", false},
		{"new file in an existing directory", filepath.Join(tmpDir, "new.json"), false},
		{"existing file", existingFile, false},
		{"directory", tmpDir, true},
		{"missing parent directory", filepath.Join(tmpDir, "missing", "manifest.json"), true},
		{"parent is a file", filepath.Join(existingFile, "manifest.json"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Packer{
				ManifestExportPath: tt.path,
			}
			err := opts.Parse(nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "--export-manifest") {
				t.Errorf("error should name --export-manifest: %v", err)
			}
		})
	}
}

func TestPacker_ParseFileMediaType(t *testing.T) {
	for _, tt := range []struct {
		ref     string
		wantErr bool
	}{
		{"a.txt", false},
		{"a.txt:", false},
		{"a.txt:application/vnd.test+json", false},
		{"a.txt:notamediatype", true},
	} {
		for _, disabled := range []bool{false, true} {
			opts := Packer{FileRefs: []string{tt.ref}, PathValidationDisabled: disabled}
			err := opts.Parse(nil)
			if (err != nil) != tt.wantErr {
				t.Errorf("Parse(%q) with PathValidationDisabled=%v error = %v, wantErr %v", tt.ref, disabled, err, tt.wantErr)
			}
			if tt.wantErr && (err == nil || !strings.Contains(err.Error(), "invalid media type of file")) {
				t.Errorf("Parse(%q) error = %v, want an invalid media type error", tt.ref, err)
			}
		}
	}
}

func TestPacker_parseAnnotations_err(t *testing.T) {
	opts := Packer{
		Annotation: Annotation{
			ManifestAnnotations: []string{"Key=Val"},
		},
		AnnotationFilePath: "this is not a file", // testFile,
	}
	if err := opts.parseAnnotations(nil); !errors.Is(err, errAnnotationConflict) {
		t.Fatalf("unexpected error: %v", err)
	}

	opts = Packer{
		AnnotationFilePath: "this is not a file", // testFile,
	}
	if err := opts.parseAnnotations(nil); err == nil {
		t.Fatalf("unexpected error: %v", err)
	}

	opts = Packer{
		Annotation: Annotation{
			ManifestAnnotations: []string{"KeyVal"},
		},
	}
	if err := opts.parseAnnotations(nil); !errors.Is(err, errAnnotationFormat) {
		t.Fatalf("unexpected error: %v", err)
	}

	opts = Packer{
		Annotation: Annotation{
			ManifestAnnotations: []string{"Key=Val1", "Key=Val2"},
		},
	}
	if err := opts.parseAnnotations(nil); !errors.Is(err, errAnnotationDuplication) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPacker_parseAnnotations_annotationFile(t *testing.T) {
	testFile := filepath.Join(t.TempDir(), "testAnnotationFile")
	err := os.WriteFile(testFile, []byte(testContent), fs.ModePerm)
	if err != nil {
		t.Fatalf("Error writing %s: %v", testFile, err)
	}
	opts := Packer{
		AnnotationFilePath: testFile,
	}

	err = opts.parseAnnotations(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(opts.Annotations, expectedResult) {
		t.Fatalf("unexpected error: %v", opts.Annotations)
	}
}

func TestPacker_parseAnnotations_invalidAnnotationFile(t *testing.T) {
	testFile := filepath.Join(t.TempDir(), "testAnnotationFile")
	if err := os.WriteFile(testFile, []byte(`{"$manifest":"value"}`), fs.ModePerm); err != nil {
		t.Fatalf("Error writing %s: %v", testFile, err)
	}
	opts := Packer{
		AnnotationFilePath: testFile,
	}

	err := opts.parseAnnotations(nil)
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(oerr.Recommendation, "http") {
		t.Errorf("recommendation should not link to docs: %q", oerr.Recommendation)
	}
	if !strings.Contains(oerr.Recommendation, `{"$manifest": {"key": "value"}, "<file>": {"key": "value"}}`) {
		t.Errorf("recommendation should show the expected format: %q", oerr.Recommendation)
	}
}

func TestPacker_parseAnnotations_trailingDataInAnnotationFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{"trailing garbage", `{"$manifest":{"a":"b"}} garbage {`},
		{"concatenated objects", `{"$manifest":{"a":"b"}}{"$manifest":{"c":"d"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testFile := filepath.Join(t.TempDir(), "testAnnotationFile")
			if err := os.WriteFile(testFile, []byte(tt.content), fs.ModePerm); err != nil {
				t.Fatalf("Error writing %s: %v", testFile, err)
			}
			opts := Packer{
				AnnotationFilePath: testFile,
			}

			err := opts.parseAnnotations(nil)
			var oerr *oerrors.Error
			if !errors.As(err, &oerr) {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.HasPrefix(oerr.Err.Error(), "invalid annotation json file") {
				t.Errorf("unexpected error message: %q", oerr.Err.Error())
			}
			if !strings.Contains(oerr.Recommendation, `{"$manifest": {"key": "value"}, "<file>": {"key": "value"}}`) {
				t.Errorf("recommendation should show the expected format: %q", oerr.Recommendation)
			}
		})
	}
}

func TestPacker_parseAnnotations_duplicateKeyInAnnotationFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{"repeated annotation key", `{"$manifest":{"k":"first","k":"second"}}`, `duplicate key "k" in "$manifest"`},
		{"repeated target", `{"$manifest":{"a":"1"},"$manifest":{"b":"2"}}`, `duplicate key "$manifest"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testFile := filepath.Join(t.TempDir(), "testAnnotationFile")
			if err := os.WriteFile(testFile, []byte(tt.content), fs.ModePerm); err != nil {
				t.Fatalf("Error writing %s: %v", testFile, err)
			}
			opts := Packer{
				AnnotationFilePath: testFile,
			}

			err := opts.parseAnnotations(nil)
			var oerr *oerrors.Error
			if !errors.As(err, &oerr) {
				t.Fatalf("unexpected error: %v", err)
			}
			if !errors.Is(oerr.Err, errDuplicateJSONKey) {
				t.Errorf("error should wrap errDuplicateJSONKey: %v", oerr.Err)
			}
			if !strings.HasPrefix(oerr.Err.Error(), "invalid annotation json file") || !strings.HasSuffix(oerr.Err.Error(), tt.wantErr) {
				t.Errorf("unexpected error message: %q", oerr.Err.Error())
			}
		})
	}
}

func TestPacker_parseAnnotations_emptyKeyInAnnotationFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{"manifest", `{"$manifest":{"":"v"}}`, `empty annotation key in "$manifest"`},
		{"file", `{"$manifest":{"k":"v"},"a.txt":{"":"v"}}`, `empty annotation key in "a.txt"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testFile := filepath.Join(t.TempDir(), "testAnnotationFile")
			if err := os.WriteFile(testFile, []byte(tt.content), fs.ModePerm); err != nil {
				t.Fatalf("Error writing %s: %v", testFile, err)
			}
			opts := Packer{
				AnnotationFilePath: testFile,
			}

			err := opts.parseAnnotations(nil)
			var oerr *oerrors.Error
			if !errors.As(err, &oerr) {
				t.Fatalf("unexpected error: %v", err)
			}
			if !errors.Is(oerr.Err, errAnnotationEmptyKey) {
				t.Errorf("error should wrap errAnnotationEmptyKey: %v", oerr.Err)
			}
			if !strings.HasPrefix(oerr.Err.Error(), "invalid annotation json file") || !strings.HasSuffix(oerr.Err.Error(), tt.wantErr) {
				t.Errorf("unexpected error message: %q", oerr.Err.Error())
			}
		})
	}
}

func TestPacker_parseAnnotations_unreadableAnnotationFile(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name string
		path string
		want error
	}{
		{"missing file", filepath.Join(dir, "missing.json"), fs.ErrNotExist},
		{"directory", dir, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Packer{
				AnnotationFilePath: tt.path,
			}
			err := opts.parseAnnotations(nil)
			if err == nil {
				t.Fatal("expected an error")
			}
			var oerr *oerrors.Error
			if errors.As(err, &oerr) {
				t.Fatalf("an unreadable file is reported as a malformed annotation file: %v", err)
			}
			var pathErr *fs.PathError
			if !errors.As(err, &pathErr) {
				t.Fatalf("error does not report the path: %v", err)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestPacker_parseAnnotations_annotationFlag(t *testing.T) {
	// Item do not contains '='
	invalidFlag0 := []string{
		"Key",
	}
	opts := Packer{
		Annotation: Annotation{
			ManifestAnnotations: invalidFlag0,
		},
	}
	err := opts.parseAnnotations(nil)
	if !errors.Is(err, errAnnotationFormat) {
		t.Fatalf("unexpected error: %v", err)
	}

	// Item has an empty key
	opts = Packer{
		Annotation: Annotation{
			ManifestAnnotations: []string{"=Val"},
		},
	}
	err = opts.parseAnnotations(nil)
	if !errors.Is(err, errAnnotationFormat) {
		t.Fatalf("unexpected error: %v", err)
	}

	// Duplication Key
	invalidFlag1 := []string{
		"Key=0",
		"Key=1",
	}
	opts = Packer{
		Annotation: Annotation{
			ManifestAnnotations: invalidFlag1,
		},
	}
	err = opts.parseAnnotations(nil)
	if !errors.Is(err, errAnnotationDuplication) {
		t.Fatalf("unexpected error: %v", err)
	}

	// Valid Annotations
	validFlag := []string{
		"Key0=",                // 1. Item not contains 'val'
		"Key1=Val",             // 2. Normal Item
		"Key2=${env:USERNAME}", // 3. Item contains variable eg. "${env:USERNAME}"
	}
	opts = Packer{
		Annotation: Annotation{
			ManifestAnnotations: validFlag,
		},
	}
	err = opts.parseAnnotations(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := opts.Annotations["$manifest"]; !ok {
		t.Fatalf("unexpected error: failed when looking for '$manifest' in annotations")
	}
	if !reflect.DeepEqual(opts.Annotations,
		map[string]map[string]string{
			"$manifest": {
				"Key0": "",
				"Key1": "Val",
				"Key2": "${env:USERNAME}",
			},
		}) {
		t.Fatalf("unexpected error: %v", errors.New("content not match"))
	}
}

func givenTestFile(t *testing.T, data string) (path string) {
	t.Helper()
	tempDir := t.TempDir()
	fileName := "test.txt"
	path = filepath.Join(tempDir, fileName)
	content := []byte(data)
	if err := os.WriteFile(path, content, 0444); err != nil {
		t.Fatal("error calling WriteFile(), error =", err)
	}
	return path
}

func TestPacker_decodeJSON(t *testing.T) {
	var annotation Annotation

	path := "nonexistent-file.json"
	err := decodeJSON(path, &annotation.Annotations)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unexpected error: %v", err)
	}

	path = givenTestFile(t, "bogus data")
	err = decodeJSON(path, &annotation.Annotations)
	if err == nil || err.Error() != "invalid character 'b' looking for beginning of value" {
		t.Fatalf("unexpected error: %v", err)
	}

	path = givenTestFile(t, "{\"annotations\":{\"org.opencontainers.image.ref.name\":\"ghcr.io/stefanprodan/podinfo:6.8.0\"}}")
	err = decodeJSON(path, &annotation.Annotations)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPacker_decodeJSON_trailingData(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr bool
	}{
		{"trailing newline", "{\"$manifest\":{\"a\":\"b\"}}\n", false},
		{"trailing whitespace", "{\"$manifest\":{\"a\":\"b\"}} \t\r\n\r\n\t ", false},
		{"trailing garbage", `{"$manifest":{"a":"b"}} garbage {`, true},
		{"concatenated objects", `{"$manifest":{"a":"b"}}{"$manifest":{"c":"d"}}`, true},
		{"concatenated objects with newline", "{\"$manifest\":{\"a\":\"b\"}}\n{\"$manifest\":{\"c\":\"d\"}}\n", true},
		{"trailing closing brace", `{"$manifest":{"a":"b"}}}`, true},
		{"trailing closing bracket", `{"$manifest":{"a":"b"}}]`, true},
		{"trailing comma", `{"$manifest":{"a":"b"}},`, true},
		{"empty file", "", true},
		{"truncated", `{"$manifest":{"a":"b"}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var annotations map[string]map[string]string
			path := givenTestFile(t, tt.data)
			err := decodeJSON(path, &annotations)
			if (err != nil) != tt.wantErr {
				t.Fatalf("decodeJSON() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestPacker_decodeJSON_duplicateKeys(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr bool
	}{
		{"no duplicates", testContent, false},
		{"same key in different objects", `{"$manifest":{"k":"1"},"$config":{"k":"2"}}`, false},
		{"keys differing in case", `{"$manifest":{"k":"1","K":"2"}}`, false},
		{"repeated annotation key", `{"$manifest":{"k":"1","k":"2"}}`, true},
		{"repeated annotation key with the same value", `{"$manifest":{"k":"1","k":"1"}}`, true},
		{"repeated escaped annotation key", `{"$manifest":{"k":"1","\u006b":"2"}}`, true},
		{"repeated target", `{"$manifest":{"a":"1"},"$manifest":{"b":"2"}}`, true},
		{"repeated file target", `{"a.txt":{"a":"1"},"b.txt":{},"a.txt":{"b":"2"}}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var annotations map[string]map[string]string
			path := givenTestFile(t, tt.data)
			err := decodeJSON(path, &annotations)
			if tt.wantErr {
				if !errors.Is(err, errDuplicateJSONKey) {
					t.Fatalf("decodeJSON() error = %v, want errDuplicateJSONKey", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeJSON() error = %v, want nil", err)
			}
		})
	}
}

func Test_checkDuplicateJSONKeys(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantDup bool
		wantErr bool
	}{
		{"scalar", `"value"`, false, false},
		{"array without duplicates", `[{"k":"1"},{"k":"2"}]`, false, false},
		{"duplicate inside an array", `[{"k":"1","k":"2"}]`, true, true},
		{"empty input", ``, false, true},
		{"invalid key", `{1:"2"}`, false, true},
		{"unterminated object", `{"k":"1"`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkDuplicateJSONKeys(json.NewDecoder(strings.NewReader(tt.data)), "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("checkDuplicateJSONKeys() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got := errors.Is(err, errDuplicateJSONKey); got != tt.wantDup {
				t.Fatalf("checkDuplicateJSONKeys() error = %v, want errDuplicateJSONKey %v", err, tt.wantDup)
			}
		})
	}
}

func TestPacker_ReproducibleTime(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "")
	var opts Packer
	got, err := opts.ReproducibleTime()
	want := time.Time{}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Unix() != want.Unix() {
		t.Fatalf("unexpected time: got %v, want %v", got, want)
	}

	t.Setenv("SOURCE_DATE_EPOCH", "-1")
	_, err = opts.ReproducibleTime()
	if err == nil {
		t.Fatalf("expected error for negative SDE: got %v", err)
	}

	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	got, err = opts.ReproducibleTime()
	want = time.Unix(1700000000, 0).UTC()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Unix() != want.Unix() {
		t.Fatalf("unexpected time: got %v, want %v", got, want)
	}

	t.Setenv("SOURCE_DATE_EPOCH", "not-a-number")
	_, err = opts.ReproducibleTime()
	if err == nil {
		t.Fatalf("expected error for malformed SDE: got %v", err)
	}
}

func TestPacker_ApplyReproducible(t *testing.T) {
	var packOpts oras.PackManifestOptions

	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	var opts Packer
	opts.ApplyReproducible(&packOpts)
	if packOpts.ManifestAnnotations[ocispec.AnnotationCreated] != "2023-11-14T22:13:20Z" {
		t.Fatalf("unexpected created: %v", packOpts.ManifestAnnotations[ocispec.AnnotationCreated])
	}

	// user-supplied created wins
	packOpts = oras.PackManifestOptions{}
	packOpts.ManifestAnnotations = map[string]string{ocispec.AnnotationCreated: "2020-01-01T00:00:00Z"}
	opts.ApplyReproducible(&packOpts)
	if packOpts.ManifestAnnotations[ocispec.AnnotationCreated] != "2020-01-01T00:00:00Z" {
		t.Fatalf("user created should win: %v", packOpts.ManifestAnnotations[ocispec.AnnotationCreated])
	}
}
