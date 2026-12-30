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

package io

import (
	"context"
	"errors"
	"io"
	"testing"
)

// noDoneContext hides Done so a read with closed chunks cannot take the
// cancellation case of the select and must inspect the context itself.
type noDoneContext struct {
	context.Context
}

func (noDoneContext) Done() <-chan struct{} {
	return nil
}

func TestContextReader_ReadClosedChunks(t *testing.T) {
	t.Run("cancellation is not reported as EOF", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		// Cancellation closes chunks, leaving a closed channel and a canceled
		// context behind.
		cr := &contextReader{
			ctx:    noDoneContext{ctx},
			chunks: make(chan readResult),
		}
		close(cr.chunks)
		buf := make([]byte, 1)
		if _, err := cr.Read(buf); !errors.Is(err, context.Canceled) {
			t.Errorf("Read() error = %v, want %v", err, context.Canceled)
		}
	})

	t.Run("end of input is EOF", func(t *testing.T) {
		cr := &contextReader{
			ctx:    context.Background(),
			chunks: make(chan readResult),
		}
		close(cr.chunks)
		buf := make([]byte, 1)
		if _, err := cr.Read(buf); !errors.Is(err, io.EOF) {
			t.Errorf("Read() error = %v, want %v", err, io.EOF)
		}
	})
}
