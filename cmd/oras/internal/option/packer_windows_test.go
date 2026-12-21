//go:build windows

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
	"errors"
	"testing"
)

func TestPacker_ParseRootedPath_windows(t *testing.T) {
	for _, path := range []string{`\a.txt`, `/a.txt`, `\dir\a.txt:application/vnd.test`} {
		opts := Packer{FileRefs: []string{path}}
		if err := opts.Parse(nil); !errors.Is(err, errPathValidation) {
			t.Errorf("Parse(%q) error = %v, want %v", path, err, errPathValidation)
		}

		opts = Packer{FileRefs: []string{path}, PathValidationDisabled: true}
		if err := opts.Parse(nil); err != nil {
			t.Errorf("Parse(%q) with --disable-path-validation error = %v, want nil", path, err)
		}
	}
}

func TestIsAbsPath_windows(t *testing.T) {
	tests := map[string]bool{
		`C:\a.txt`:         true,
		`\\server\share\a`: true,
		`\a.txt`:           true,
		`/a.txt`:           true,
		`C:a.txt`:          false,
		`a.txt`:            false,
		`dir\a.txt`:        false,
		`..\a.txt`:         false,
		"":                 false,
	}
	for path, want := range tests {
		if got := IsAbsPath(path); got != want {
			t.Errorf("IsAbsPath(%q) = %v, want %v", path, got, want)
		}
	}
}
