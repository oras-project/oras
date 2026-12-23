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
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"oras.land/oras/cmd/oras/internal/output"
)

func TestBackupHandler_OnTarExported(t *testing.T) {
	path := "test.tar"
	tests := []struct {
		name    string
		out     io.Writer
		size    int64
		wantErr bool
		want    string
	}{
		{
			name:    "good path with 1KiB size",
			out:     &bytes.Buffer{},
			size:    int64(1024),
			wantErr: false,
			want:    fmt.Sprintf("Exported to %s (1 KB)\n", path),
		},
		{
			name:    "good path with 0 size",
			out:     &bytes.Buffer{},
			size:    0,
			wantErr: false,
			want:    fmt.Sprintf("Exported to %s (0  B)\n", path),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			printer := output.NewPrinter(tt.out, os.Stderr)
			bh := NewBackupHandler([]string{"any"}, printer, false)
			if err := bh.OnTarExported(path, tt.size); (err != nil) != tt.wantErr {
				t.Errorf("OnTarExported() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				got := tt.out.(*bytes.Buffer).String()
				if got != tt.want {
					t.Errorf("OnTarExported() got = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestBackupHandler_OnTarExporting(t *testing.T) {
	path := "test.tar"
	tests := []struct {
		name    string
		out     io.Writer
		wantErr bool
		want    string
	}{
		{
			name:    "good path",
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    fmt.Sprintf("Exporting to %s\n", path),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			printer := output.NewPrinter(tt.out, os.Stderr)
			bh := NewBackupHandler([]string{"any"}, printer, false)
			if err := bh.OnTarExporting(path); (err != nil) != tt.wantErr {
				t.Errorf("OnTarExporting() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				got := tt.out.(*bytes.Buffer).String()
				if got != tt.want {
					t.Errorf("OnTarExporting() got = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestBackupHandler_OnArtifactPulled(t *testing.T) {
	tag := "latest"
	referrerCount := 3
	tests := []struct {
		name    string
		out     io.Writer
		wantErr bool
		want    string
	}{
		{
			name:    "good path",
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    fmt.Sprintf("Pulled tag %s with %d referrer(s)\n", tag, referrerCount),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			printer := output.NewPrinter(tt.out, os.Stderr)
			bh := NewBackupHandler([]string{"any"}, printer, false)
			if err := bh.OnArtifactPulled(tag, referrerCount); (err != nil) != tt.wantErr {
				t.Errorf("OnArtifactPulled() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				got := tt.out.(*bytes.Buffer).String()
				if got != tt.want {
					t.Errorf("OnArtifactPulled() got = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestBackupHandler_OnTagsFound(t *testing.T) {
	repo := "testRepo"
	tests := []struct {
		name    string
		tags    []string
		out     io.Writer
		wantErr bool
		want    string
	}{
		{
			name:    "good path with few tags",
			tags:    []string{"t1", "t2"},
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    fmt.Sprintf("Found 2 tag(s) in %s: t1, t2\n", repo),
		},
		{
			name:    "good path with exactly 5 tags",
			tags:    []string{"t1", "t2", "t3", "t4", "t5"},
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    fmt.Sprintf("Found 5 tag(s) in %s: t1, t2, t3, t4, t5\n", repo),
		},
		{
			name:    "good path with more than 5 tags",
			tags:    []string{"t1", "t2", "t3", "t4", "t5", "t6"},
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    fmt.Sprintf("Found 6 tag(s) in %s:\nt1\nt2\nt3\nt4\nt5\nt6\n", repo),
		},
		{
			name:    "error writing heading",
			tags:    []string{"t1", "t2", "t3", "t4", "t5", "t6"},
			out:     &errorWriter{},
			wantErr: true,
		},
		{
			name:    "error writing tag",
			tags:    []string{"t1", "t2", "t3", "t4", "t5", "t6"},
			out:     &failAfterWriter{failAfter: 1},
			wantErr: true,
		},
		{
			name:    "good path with no tags",
			tags:    []string{},
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    "No tags found in " + repo + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			printer := output.NewPrinter(tt.out, os.Stderr)
			bh := NewBackupHandler([]string{repo}, printer, false)
			if err := bh.OnTagsFound(tt.tags); (err != nil) != tt.wantErr {
				t.Fatalf("OnTagsFound() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				got := tt.out.(*bytes.Buffer).String()
				if got != tt.want {
					t.Errorf("OnTagsFound() got = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestBackupHandler_Render(t *testing.T) {
	tests := []struct {
		name    string
		wantErr bool
	}{
		{
			name:    "good path",
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bh := &BackupHandler{}
			if err := bh.Render(); (err != nil) != tt.wantErr {
				t.Errorf("Render() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestBackupHandler_OnBackupCompleted(t *testing.T) {
	repo := "testRepo"
	path := "testPath"
	tagsCount := 5
	duration := time.Second * 30
	tests := []struct {
		name    string
		out     io.Writer
		wantErr bool
		want    string
	}{
		{
			name:    "good path",
			out:     &bytes.Buffer{},
			wantErr: false,
			want:    fmt.Sprintf("Successfully backed up %d tag(s) from %q to %q in %s.\n", tagsCount, repo, path, "30s"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			printer := output.NewPrinter(tt.out, os.Stderr)
			bh := NewBackupHandler([]string{repo}, printer, false)
			if err := bh.OnBackupCompleted(tagsCount, path, duration); (err != nil) != tt.wantErr {
				t.Errorf("OnBackupCompleted() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				got := tt.out.(*bytes.Buffer).String()
				if got != tt.want {
					t.Errorf("OnBackupCompleted() got = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

type failAfterWriter struct {
	writes    int
	failAfter int
}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	if w.writes >= w.failAfter {
		return 0, fmt.Errorf("got an error")
	}
	w.writes++
	return len(p), nil
}

func TestBackupHandler_multipleRepositories(t *testing.T) {
	repos := []string{"localhost:5000/a", "localhost:5000/b"}

	out := &bytes.Buffer{}
	bh := NewBackupHandler(repos, output.NewPrinter(out, os.Stderr), false)
	if err := bh.OnTagsFound([]string{"localhost:5000/a:v1", "localhost:5000/b:v1", "localhost:5000/a:v2"}); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "Found 2 repository(ies) with 3 tag(s):\n  - localhost:5000/a: v1, v2\n  - localhost:5000/b: v1\n"; got != want {
		t.Errorf("OnTagsFound() got = %q, want %q", got, want)
	}

	out.Reset()
	if err := bh.OnBackupCompleted(3, "bases.tar", time.Second); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), fmt.Sprintf("Successfully backed up 3 tag(s) from 2 repository(ies) to %q in 1s.\n", "bases.tar"); got != want {
		t.Errorf("OnBackupCompleted() got = %q, want %q", got, want)
	}
}

func TestBackupHandler_dryRun(t *testing.T) {
	for _, tt := range []struct {
		name          string
		repos         []string
		wantCompleted string
	}{
		{
			name:          "one repository",
			repos:         []string{"localhost:5000/a"},
			wantCompleted: "Dry run complete: 2 tag(s) from \"localhost:5000/a\" would be backed up to \"backup.tar\" (no data written)\n",
		},
		{
			name:          "several repositories",
			repos:         []string{"localhost:5000/a", "localhost:5000/b"},
			wantCompleted: "Dry run complete: 2 tag(s) from 2 repository(ies) would be backed up to \"backup.tar\" (no data written)\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			bh := NewBackupHandler(tt.repos, output.NewPrinter(out, os.Stderr), true)
			if err := bh.OnArtifactPulled("v1", 2); err != nil {
				t.Fatal(err)
			}
			if err := bh.OnBackupSizeEstimated(1024); err != nil {
				t.Fatal(err)
			}
			if err := bh.OnBackupCompleted(2, "backup.tar", time.Second); err != nil {
				t.Fatal(err)
			}
			want := "Dry run: would pull tag v1 with 2 referrer(s)\nEstimated backup size: 1 KB\n" + tt.wantCompleted
			if got := out.String(); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}
