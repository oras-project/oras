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

package match

import (
	"strings"
	"testing"

	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
)

func TestNewStateMachine_ValidCommands(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "push with positional args",
			args: []string{"push", "localhost:5000/repo:v1", "file.txt"},
		},
		{
			name: "attach with positional args",
			args: []string{"attach", "localhost:5000/repo:v1", "file.txt"},
		},
		{
			name: "pull",
			args: []string{"pull", "localhost:5000/repo:v1"},
		},
		{
			name: "copy",
			args: []string{"copy", "localhost:5000/src:v1", "localhost:5000/dst:v1"},
		},
		{
			name: "cp with flags before positional args",
			args: []string{"cp", "--include-referrers", "src", "dst"},
		},
		{
			name: "backup",
			args: []string{"backup", "localhost:5000/repo:v1", "--output", "out.tar"},
		},
		{
			name: "restore",
			args: []string{"restore", "--input", "out.tar", "localhost:5000/repo"},
		},
		{
			name: "manifest push",
			args: []string{"manifest", "push", "localhost:5000/repo:v1", "-", "--verbose"},
		},
		{
			name: "blob push",
			args: []string{"blob", "push", "localhost:5000/repo@sha256:abc", "-", "--size", "12"},
		},
		{
			name: "pre-joined manifest push",
			args: []string{"manifest push"},
		},
		{
			name: "pre-joined blob push",
			args: []string{"blob push"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sm, err := newStateMachine(tt.args)
			if err != nil {
				t.Fatalf("newStateMachine(%v) returned unexpected error: %v", tt.args, err)
			}
			if sm == nil {
				t.Fatalf("newStateMachine(%v) returned nil stateMachine", tt.args)
			}
		})
	}
}

func TestNewStateMachine_UnrecognizedCommands(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantInErr string
		notInErr  string
	}{
		{
			name:      "bare manifest command",
			args:      []string{"manifest"},
			wantInErr: `"manifest"`,
		},
		{
			name:      "bare blob command",
			args:      []string{"blob"},
			wantInErr: `"blob"`,
		},
		{
			name:      "manifest fetch subcommand",
			args:      []string{"manifest", "fetch", "localhost:5000/repo:v1"},
			wantInErr: `"manifest fetch"`,
		},
		{
			name:      "manifest delete subcommand",
			args:      []string{"manifest", "delete", "localhost:5000/repo:v1"},
			wantInErr: `"manifest delete"`,
		},
		{
			name:      "manifest fetch-config subcommand",
			args:      []string{"manifest", "fetch-config", "localhost:5000/repo:v1"},
			wantInErr: `"manifest fetch-config"`,
		},
		{
			name:      "manifest index create subcommand",
			args:      []string{"manifest", "index", "create", "localhost:5000/repo:v1"},
			wantInErr: `"manifest index"`,
		},
		{
			name:      "blob fetch subcommand",
			args:      []string{"blob", "fetch", "localhost:5000/repo@sha256:abc"},
			wantInErr: `"blob fetch"`,
		},
		{
			name:      "blob delete subcommand",
			args:      []string{"blob", "delete", "localhost:5000/repo@sha256:abc"},
			wantInErr: `"blob delete"`,
		},
		{
			name:      "unsupported top-level command",
			args:      []string{"version"},
			wantInErr: `"version"`,
		},
		{
			name:      "unknown command with subcommand",
			args:      []string{"unknown", "push"},
			wantInErr: `"unknown push"`,
		},
		{
			name:      "nil args",
			args:      nil,
			wantInErr: `""`,
		},
		{
			name:      "empty args",
			args:      []string{},
			wantInErr: `""`,
		},
		{
			name:      "empty string token",
			args:      []string{""},
			wantInErr: `""`,
		},
		{
			name:      "flag-only args",
			args:      []string{"--help"},
			wantInErr: `""`,
		},
		{
			name:      "leading flag before command",
			args:      []string{"--verbose", "push"},
			wantInErr: `""`,
		},
		{
			name:      "unknown command does not leak password value",
			args:      []string{"unknown", "--password", "super-secret"},
			wantInErr: `"unknown"`,
			notInErr:  "super-secret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sm, err := newStateMachine(tt.args)
			if err == nil {
				t.Fatalf("newStateMachine(%v) expected error, got nil stateMachine=%v", tt.args, sm)
			}
			if !strings.Contains(err.Error(), tt.wantInErr) {
				t.Errorf("newStateMachine(%v) error = %q, want substring %q", tt.args, err.Error(), tt.wantInErr)
			}
			if tt.notInErr != "" && strings.Contains(err.Error(), tt.notInErr) {
				t.Errorf("newStateMachine(%v) error = %q unexpectedly contains %q", tt.args, err.Error(), tt.notInErr)
			}
		})
	}
}

func TestStatusMatcher_Match(t *testing.T) {
	manifestKey := StateKey{Digest: "bc1a59d49fc7", Name: "application/vnd.oci.image.manifest.v1+json"}
	blobKey := StateKey{Digest: "e1ca41574914", Name: "application/vnd.oci.image.layer.v1.tar"}
	fileKey := StateKey{Digest: "a1b2c3d4e5f6", Name: "hello.txt"}

	tests := []struct {
		name         string
		args         []string
		keys         []StateKey
		verbose      bool
		successCount int
		output       string
		wantFail     bool
	}{
		{
			name:         "manifest push uploading to uploaded",
			args:         []string{"manifest", "push", "localhost:5000/repo:v1", "-", "--verbose"},
			keys:         []StateKey{manifestKey},
			verbose:      true,
			successCount: 1,
			output: strings.Join([]string{
				"Uploading bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
				"Uploaded  bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
				"Pushed [registry] localhost:5000/repo:v1",
				"Digest: sha256:bc1a59d49fc7",
			}, "\n"),
		},
		{
			name:         "manifest push exists",
			args:         []string{"manifest", "push", "localhost:5000/repo:v1", "-"},
			keys:         []StateKey{manifestKey},
			verbose:      true,
			successCount: 1,
			output:       "Exists    bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json\n",
		},
		{
			name:         "blob push uploading to uploaded",
			args:         []string{"blob", "push", "localhost:5000/repo@sha256:e1ca41574914", "-"},
			keys:         []StateKey{blobKey},
			verbose:      true,
			successCount: 1,
			output: strings.Join([]string{
				"Uploading e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Uploaded  e1ca41574914 application/vnd.oci.image.layer.v1.tar",
			}, "\n"),
		},
		{
			name:         "blob push exists",
			args:         []string{"blob", "push", "localhost:5000/repo@sha256:e1ca41574914", "blob.tar"},
			keys:         []StateKey{blobKey},
			verbose:      true,
			successCount: 1,
			output:       "Exists    e1ca41574914 application/vnd.oci.image.layer.v1.tar\n",
		},
		{
			name:         "push supports upload, exists, and skipped",
			args:         []string{"push", "localhost:5000/repo:v1", "hello.txt"},
			keys:         []StateKey{fileKey, blobKey, manifestKey},
			verbose:      true,
			successCount: 3,
			output: strings.Join([]string{
				"Uploading a1b2c3d4e5f6 hello.txt",
				"Uploaded  a1b2c3d4e5f6 hello.txt",
				"Exists    e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Skipped   bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
			}, "\n"),
		},
		{
			name:         "attach supports upload, exists, and skipped",
			args:         []string{"attach", "localhost:5000/repo:v1", "hello.txt"},
			keys:         []StateKey{fileKey, blobKey, manifestKey},
			verbose:      true,
			successCount: 3,
			output: strings.Join([]string{
				"Uploading a1b2c3d4e5f6 hello.txt",
				"Uploaded  a1b2c3d4e5f6 hello.txt",
				"Exists    e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Skipped   bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
			}, "\n"),
		},
		{
			name:         "pull supports downloading, processing, restored, and skipped",
			args:         []string{"pull", "localhost:5000/repo:v1"},
			keys:         []StateKey{fileKey, blobKey, manifestKey},
			verbose:      true,
			successCount: 3,
			output: strings.Join([]string{
				"Downloading a1b2c3d4e5f6 hello.txt",
				"Processing  a1b2c3d4e5f6 hello.txt",
				"Downloaded  a1b2c3d4e5f6 hello.txt",
				"Restored    e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Skipped     bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
			}, "\n"),
		},
		{
			name:         "cp supports copying, mounted, exists, and skipped",
			args:         []string{"cp", "--include-referrers", "src", "dst"},
			keys:         []StateKey{fileKey, blobKey, manifestKey},
			verbose:      true,
			successCount: 3,
			output: strings.Join([]string{
				"Copying a1b2c3d4e5f6 hello.txt",
				"Copied  a1b2c3d4e5f6 hello.txt",
				"Mounted e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Skipped bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
			}, "\n"),
		},
		{
			name:         "copy alias supports exists",
			args:         []string{"copy", "src", "dst"},
			keys:         []StateKey{manifestKey},
			verbose:      true,
			successCount: 1,
			output:       "Exists  bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json\n",
		},
		{
			name:         "backup supports pulling, exists, and skipped",
			args:         []string{"backup", "localhost:5000/repo:v1", "--output", "out.tar"},
			keys:         []StateKey{fileKey, blobKey, manifestKey},
			verbose:      true,
			successCount: 3,
			output: strings.Join([]string{
				"Pulling   a1b2c3d4e5f6 hello.txt",
				"Pulled    a1b2c3d4e5f6 hello.txt",
				"Exists    e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Skipped   bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
			}, "\n"),
		},
		{
			name:         "restore supports pushing, exists, and skipped",
			args:         []string{"restore", "--input", "out.tar", "localhost:5000/repo"},
			keys:         []StateKey{fileKey, blobKey, manifestKey},
			verbose:      true,
			successCount: 3,
			output: strings.Join([]string{
				"Pushing   a1b2c3d4e5f6 hello.txt",
				"Pushed    a1b2c3d4e5f6 hello.txt",
				"Exists    e1ca41574914 application/vnd.oci.image.layer.v1.tar",
				"Skipped   bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json",
			}, "\n"),
		},
		{
			name:         "manifest push rejects skipped",
			args:         []string{"manifest", "push", "localhost:5000/repo:v1", "-"},
			keys:         []StateKey{manifestKey},
			verbose:      true,
			successCount: 1,
			output:       "Skipped   bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json\n",
			wantFail:     true,
		},
		{
			name:         "blob push rejects skipped",
			args:         []string{"blob", "push", "localhost:5000/repo@sha256:e1ca41574914", "-"},
			keys:         []StateKey{blobKey},
			verbose:      true,
			successCount: 1,
			output:       "Skipped   e1ca41574914 application/vnd.oci.image.layer.v1.tar\n",
			wantFail:     true,
		},
		{
			name:         "manifest push rejects uploaded without uploading",
			args:         []string{"manifest", "push", "localhost:5000/repo:v1", "-"},
			keys:         []StateKey{manifestKey},
			verbose:      true,
			successCount: 1,
			output:       "Uploaded  bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json\n",
			wantFail:     true,
		},
		{
			name:         "mismatched success count fails",
			args:         []string{"manifest", "push", "localhost:5000/repo:v1", "-"},
			keys:         []StateKey{manifestKey},
			verbose:      true,
			successCount: 2,
			output:       "Exists    bc1a59d49fc7 application/vnd.oci.image.manifest.v1+json\n",
			wantFail:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gomega.RegisterFailHandler(func(message string, _ ...int) {
				t.Fatalf("unexpected gomega failure: %s", message)
			})
			matcher := NewStatusMatcher(tt.keys, tt.args, tt.verbose, tt.successCount)
			err := gomega.InterceptGomegaFailure(func() {
				matcher.Match(gbytes.BufferWithBytes([]byte(tt.output)))
			})
			if tt.wantFail && err == nil {
				t.Fatalf("Match() expected failure, succeeded")
			}
			if !tt.wantFail && err != nil {
				t.Fatalf("Match() unexpected failure: %v", err)
			}
		})
	}
}
