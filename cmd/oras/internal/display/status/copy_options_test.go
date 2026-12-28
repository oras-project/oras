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
	"context"
	"errors"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
)

var (
	errSkipped = errors.New("skipped")
	errPre     = errors.New("pre")
	errPost    = errors.New("post")
	errMounted = errors.New("mounted")
)

// graphHandler returns a different error from each callback.
type graphHandler struct{}

func (graphHandler) OnCopySkipped(context.Context, ocispec.Descriptor) error { return errSkipped }
func (graphHandler) PreCopy(context.Context, ocispec.Descriptor) error       { return errPre }
func (graphHandler) PostCopy(context.Context, ocispec.Descriptor) error      { return errPost }

type mountHandler struct{ graphHandler }

func (mountHandler) OnMounted(context.Context, ocispec.Descriptor) error { return errMounted }

func TestApplyTo(t *testing.T) {
	tests := []struct {
		name        string
		handler     CopyGraphHandler
		wantMounted error
	}{
		{name: "handler without OnMounted", handler: graphHandler{}},
		{name: "handler with OnMounted", handler: mountHandler{}, wantMounted: errMounted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := oras.CopyGraphOptions{Concurrency: 7}
			ApplyTo(tt.handler, &opts)

			for _, callback := range []struct {
				name string
				call func(context.Context, ocispec.Descriptor) error
				want error
			}{
				{name: "OnCopySkipped", call: opts.OnCopySkipped, want: errSkipped},
				{name: "PreCopy", call: opts.PreCopy, want: errPre},
				{name: "PostCopy", call: opts.PostCopy, want: errPost},
				{name: "OnMounted", call: opts.OnMounted, want: tt.wantMounted},
			} {
				if callback.call == nil {
					if callback.want != nil {
						t.Errorf("%s is not set", callback.name)
					}
					continue
				}
				if err := callback.call(context.Background(), ocispec.Descriptor{}); !errors.Is(err, callback.want) || callback.want == nil {
					t.Errorf("%s returned %v, want %v", callback.name, err, callback.want)
				}
			}
			if opts.Concurrency != 7 {
				t.Errorf("Concurrency = %d, want 7", opts.Concurrency)
			}
		})
	}
}
