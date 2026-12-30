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

package status

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/testutils"
)

var errGoldenPush = errors.New("push failed")

func titled(desc ocispec.Descriptor, title string) ocispec.Descriptor {
	desc.Annotations = map[string]string{ocispec.AnnotationTitle: title}
	return desc
}

// goldenGraph is an image with a config, a layer, a second layer with the same
// content and another title, and a layer that the destination already has.
type goldenGraph struct {
	testutils.MockFetcher
	root   ocispec.Descriptor
	exists ocispec.Descriptor
}

func newGoldenGraph(t *testing.T) (goldenGraph, oras.GraphTarget) {
	t.Helper()
	g := goldenGraph{MockFetcher: testutils.NewMockFetcher()}
	same := g.PushBlob("test/layer", bytes.Repeat([]byte("same"), 1024))
	g.exists = titled(g.PushBlob("test/layer", []byte("exists")), "exists.txt")
	g.root = titled(g.PushOCIImage(nil, g.PushBlob("test/config", []byte("{}")),
		titled(same, "first.txt"), titled(same, "second.txt"), g.exists), "image")

	dst := memory.New()
	if err := dst.Push(context.Background(), g.exists, strings.NewReader("exists")); err != nil {
		t.Fatal(err)
	}
	return g, dst
}

// copyTo copies the graph as the commands do. A mount is only reported by a
// handler that the commands would connect to it.
func (g goldenGraph) copyTo(t *testing.T, handler CopyStatusHandler, dst oras.GraphTarget) error {
	t.Helper()
	ctx := context.Background()
	tracked, stop, err := handler.TrackTarget(dst)
	if err != nil {
		t.Fatalf("TrackTarget() error = %v", err)
	}
	opts := oras.CopyGraphOptions{Concurrency: 1}
	ApplyTo(handler, &opts)
	copyErr := oras.CopyGraph(ctx, g.Fetcher.(content.ReadOnlyStorage), tracked, g.root, opts)
	if copyErr == nil && opts.OnMounted != nil {
		if err := opts.OnMounted(ctx, g.ImageLayer); err != nil {
			t.Errorf("OnMounted() error = %v", err)
		}
	}
	if err := stop(); err != nil {
		t.Errorf("stop() error = %v", err)
	}
	return copyErr
}

// failingTarget reads the content with the given title and then fails to push
// it.
type failingTarget struct {
	oras.GraphTarget
	title string
}

func (f failingTarget) Push(ctx context.Context, desc ocispec.Descriptor, r io.Reader) error {
	if desc.Annotations[ocispec.AnnotationTitle] == f.title {
		// A progress update is dropped if the previous one is still pending, so
		// send many of them.
		for buf := make([]byte, 1); ; runtime.Gosched() {
			if _, err := r.Read(buf); err != nil {
				return errGoldenPush
			}
		}
	}
	return f.GraphTarget.Push(ctx, desc, r)
}

var (
	ansiSequence = regexp.MustCompile(`\x1b(\[[0-9;?]*[A-Za-z]|7)`)
	rowBar       = regexp.MustCompile(`\[[ .]*\]\([^)]*\)`)
	rowProgress  = regexp.MustCompile(` +[0-9.-]+/[0-9.]+ +[KMG]?B +[0-9.]+% +\S+$`)
)

// lastFrame returns the mark, prompt and name of the rows that stay on the
// terminal. A terminal of unknown size shows five rows.
func lastFrame(out string) string {
	lines := strings.Split(out, console.Restore)
	rows := min(strings.Count(out, console.Restore+"\n")/2, console.MinHeight/2)
	var frame []string
	for i := len(lines) - 1; i >= 0 && len(frame) < rows; i-- {
		line := strings.TrimSpace(ansiSequence.ReplaceAllString(lines[i], ""))
		if line == "" || strings.HasPrefix(line, "└─") {
			continue
		}
		line = rowBar.ReplaceAllString(rowProgress.ReplaceAllString(line, ""), "[bar]")
		frame = append(frame, line)
	}
	slices.Reverse(frame)
	return strings.Join(frame, "\n") + "\n"
}

// captureTTY returns what run writes to the terminal.
func captureTTY(t *testing.T, run func(tty console.Terminal)) string {
	t.Helper()
	reader, tty, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	captured := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, reader)
		captured <- buf.String()
	}()
	run(console.NewFileTerminal(tty))
	if err := tty.Close(); err != nil {
		t.Error(err)
	}
	return <-captured
}

// TestCopyStatusHandlers_golden pins what users see for each command that
// copies a graph.
func TestCopyStatusHandlers_golden(t *testing.T) {
	tests := []struct {
		command    string
		text       func(*output.Printer, content.Fetcher) CopyStatusHandler
		tty        func(console.Terminal, content.Fetcher) CopyStatusHandler
		noFetcher  bool // the handler reads from the target instead
		wantText   string
		wantTTY    string
		wantFailed string
	}{
		{
			command: "push",
			text:    func(p *output.Printer, f content.Fetcher) CopyStatusHandler { return NewTextPushHandler(p, f) },
			tty:     func(tty console.Terminal, f content.Fetcher) CopyStatusHandler { return NewTTYPushHandler(tty, f) },
			wantText: `
Uploading 44136fa355b3 test/config
Uploaded  44136fa355b3 test/config
Uploading 2126cf39c76f first.txt
Uploaded  2126cf39c76f first.txt
Exists    ad5aabc97d88 exists.txt
Uploading fbcf9ed72235 image
Exists    2126cf39c76f second.txt
Uploaded  fbcf9ed72235 image
`,
			wantTTY: `
✓ Uploaded  test/config
✓ Uploaded  first.txt
✓ Exists    exists.txt
✓ Uploaded  image
✓ Skipped   second.txt
`,
			wantFailed: `
✓ Uploaded  test/config
✗ [bar] Uploading first.txt
`,
		},
		{
			command: "attach",
			text:    func(p *output.Printer, f content.Fetcher) CopyStatusHandler { return NewTextAttachHandler(p, f) },
			tty:     func(tty console.Terminal, f content.Fetcher) CopyStatusHandler { return NewTTYAttachHandler(tty, f) },
			wantText: `
Uploading 44136fa355b3 test/config
Uploaded  44136fa355b3 test/config
Uploading 2126cf39c76f first.txt
Uploaded  2126cf39c76f first.txt
Exists    ad5aabc97d88 exists.txt
Uploading fbcf9ed72235 image
Exists    2126cf39c76f second.txt
Uploaded  fbcf9ed72235 image
`,
			wantTTY: `
✓ Uploaded  test/config
✓ Uploaded  first.txt
✓ Exists    exists.txt
✓ Uploaded  image
✓ Skipped   second.txt
`,
			wantFailed: `
✓ Uploaded  test/config
✗ [bar] Uploading first.txt
`,
		},
		{
			command: "cp",
			text:    func(p *output.Printer, f content.Fetcher) CopyStatusHandler { return NewTextCopyHandler(p, f) },
			tty:     func(tty console.Terminal, f content.Fetcher) CopyStatusHandler { return NewTTYCopyHandler(tty, f) },
			wantText: `
Copying 44136fa355b3 test/config
Copied  44136fa355b3 test/config
Copying 2126cf39c76f first.txt
Copied  2126cf39c76f first.txt
Exists  ad5aabc97d88 exists.txt
Copying fbcf9ed72235 image
Skipped 2126cf39c76f second.txt
Copied  fbcf9ed72235 image
Mounted f6b87e8e0fe1 layer
`,
			wantTTY: `
✓ Copied  first.txt
✓ Exists  exists.txt
✓ Copied  image
✓ Skipped second.txt
✓ Mounted layer
`,
			wantFailed: `
✓ Copied  test/config
✗ [bar] Copying first.txt
`,
		},
		{
			command: "backup",
			text:    func(p *output.Printer, f content.Fetcher) CopyStatusHandler { return NewTextBackupHandler(p, f) },
			tty:     func(tty console.Terminal, f content.Fetcher) CopyStatusHandler { return NewTTYBackupHandler(tty, f) },
			wantText: `
Pulling   44136fa355b3 test/config
Pulled    44136fa355b3 test/config
Pulling   2126cf39c76f first.txt
Pulled    2126cf39c76f first.txt
Exists    ad5aabc97d88 exists.txt
Pulling   fbcf9ed72235 image
Skipped   2126cf39c76f second.txt
Pulled    fbcf9ed72235 image
`,
			wantTTY: `
✓ Pulled    test/config
✓ Pulled    first.txt
✓ Exists    exists.txt
✓ Pulled    image
✓ Skipped   second.txt
`,
			wantFailed: `
✓ Pulled    test/config
✗ [bar] Pulling   first.txt
`,
		},
		{
			command:   "restore",
			text:      func(p *output.Printer, f content.Fetcher) CopyStatusHandler { return NewTextRestoreHandler(p, f) },
			tty:       func(tty console.Terminal, f content.Fetcher) CopyStatusHandler { return NewTTYRestoreHandler(tty, f) },
			noFetcher: true,
			wantText: `
Pushing   44136fa355b3 test/config
Pushed    44136fa355b3 test/config
Pushing   2126cf39c76f first.txt
Pushed    2126cf39c76f first.txt
Exists    ad5aabc97d88 exists.txt
Pushing   fbcf9ed72235 image
Skipped   2126cf39c76f second.txt
Pushed    fbcf9ed72235 image
`,
			wantTTY: `
✓ Pushed    test/config
✓ Pushed    first.txt
✓ Exists    exists.txt
✓ Pushed    image
✓ Skipped   second.txt
`,
			wantFailed: `
✓ Pushed    test/config
✗ [bar] Pushing   first.txt
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			g, dst := newGoldenGraph(t)
			fetcher := g.Fetcher
			if tt.noFetcher {
				fetcher = testutils.NewErrorFetcher()
			}

			var buf bytes.Buffer
			printer := output.NewPrinter(&buf, os.Stderr)
			printer.Verbose = true
			if err := g.copyTo(t, tt.text(printer, fetcher), dst); err != nil {
				t.Fatalf("copy with text output: %v", err)
			}
			if got := "\n" + buf.String(); got != tt.wantText {
				t.Errorf("text output:\n%s\nwant:\n%s", got, tt.wantText)
			}

			_, dst = newGoldenGraph(t)
			out := captureTTY(t, func(tty console.Terminal) {
				if err := g.copyTo(t, tt.tty(tty, fetcher), dst); err != nil {
					t.Errorf("copy with TTY output: %v", err)
				}
			})
			if got := "\n" + lastFrame(out); got != tt.wantTTY {
				t.Errorf("TTY output:\n%s\nwant:\n%s", got, tt.wantTTY)
			}

			// a failed row keeps the prompt of a copy in progress
			_, dst = newGoldenGraph(t)
			out = captureTTY(t, func(tty console.Terminal) {
				err := g.copyTo(t, tt.tty(tty, fetcher), failingTarget{dst, "first.txt"})
				if !errors.Is(err, errGoldenPush) {
					t.Errorf("copy error = %v, want %v", err, errGoldenPush)
				}
			})
			if got := "\n" + lastFrame(out); got != tt.wantFailed {
				t.Errorf("TTY output of a failed copy:\n%s\nwant:\n%s", got, tt.wantFailed)
			}
		})
	}
}

// TestCopyStatusHandlers_secondTitles checks that PostCopy reports the other
// names of layers that already existed or were mounted.
func TestCopyStatusHandlers_secondTitles(t *testing.T) {
	src := testutils.NewMockFetcher()
	existing := titled(src.PushBlob("test/layer", []byte("exists")), "exists.txt")
	mounted := src.ImageLayer
	root := titled(src.PushOCIImage(nil, src.Config,
		existing, titled(existing, "exists-alias.txt"),
		mounted, titled(mounted, "layer-alias.txt")), "image")

	report := func(handler CopyHandler) {
		ctx := context.Background()
		_, stop, err := handler.TrackTarget(memory.New())
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := stop(); err != nil {
				t.Error(err)
			}
		}()
		if err := handler.OnCopySkipped(ctx, existing); err != nil {
			t.Fatal(err)
		}
		if err := handler.OnMounted(ctx, mounted); err != nil {
			t.Fatal(err)
		}
		if err := handler.PostCopy(ctx, root); err != nil {
			t.Fatal(err)
		}
	}

	var buf bytes.Buffer
	report(NewTextCopyHandler(output.NewPrinter(&buf, os.Stderr), src.Fetcher))
	wantText := `Exists  ad5aabc97d88 exists.txt
Mounted f6b87e8e0fe1 layer
Skipped ad5aabc97d88 exists-alias.txt
Skipped f6b87e8e0fe1 layer-alias.txt
Copied  ` + descriptor.ShortDigest(root) + ` image
`
	if got := buf.String(); got != wantText {
		t.Errorf("text output:\n%s\nwant:\n%s", got, wantText)
	}

	out := captureTTY(t, func(tty console.Terminal) {
		report(NewTTYCopyHandler(tty, src.Fetcher))
	})
	wantTTY := `✓ Exists  exists.txt
✓ Mounted layer
✓ Skipped exists-alias.txt
✓ Skipped layer-alias.txt
`
	if got := lastFrame(out); got != wantTTY {
		t.Errorf("TTY output:\n%s\nwant:\n%s", got, wantTTY)
	}
}
