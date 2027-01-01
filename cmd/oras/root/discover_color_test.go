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

package root

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
)

func TestDiscoverCmd_treeColors(t *testing.T) {
	layout := t.TempDir()
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := oras.PackManifest(t.Context(), store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(t.Context(), subject, "v1"); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name       string
		stdoutTTY  bool
		stderrTTY  bool
		flag       string
		wantColors bool
	}{
		{name: "both are terminals", stdoutTTY: true, stderrTTY: true, wantColors: true},
		{name: "only stdout is a terminal", stdoutTTY: true, wantColors: true},
		{name: "only stderr is a terminal", stderrTTY: true},
		{name: "no terminal"},
		{name: "--no-tty", stdoutTTY: true, stderrTTY: true, flag: "--no-tty"},
		{name: "--no-tty=false", stderrTTY: true, flag: "--no-tty=false", wantColors: true},
		{name: "--debug", stdoutTTY: true, stderrTTY: true, flag: "--debug"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stdout, err := os.Create(filepath.Join(t.TempDir(), "tree"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stdout.Close() }()

			original := isTerminal
			defer func() { isTerminal = original }()
			isTerminal = func(fd int) bool {
				switch fd {
				case int(stdout.Fd()):
					return tt.stdoutTTY
				case int(os.Stderr.Fd()):
					return tt.stderrTTY
				}
				return false
			}

			cmd := discoverCmd()
			args := []string{"--oci-layout", layout + ":v1"}
			if tt.flag != "" {
				args = append(args, tt.flag)
			}
			cmd.SetArgs(args)
			cmd.SetOut(stdout)
			cmd.SetErr(io.Discard)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatal(err)
			}

			tree, err := os.ReadFile(stdout.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(tree), subject.Digest.String()) {
				t.Errorf("output %q does not contain the digest %s", tree, subject.Digest)
			}
			if got := strings.Contains(string(tree), "\x1b["); got != tt.wantColors {
				t.Errorf("colors in the output = %v, want %v, output = %q", got, tt.wantColors, tree)
			}
		})
	}
}
