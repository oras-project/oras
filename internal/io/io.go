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
	"bytes"
	"context"
	"errors"
	"io"
)

// ReadLine reads a line from the reader with trailing \r dropped.
func ReadLine(reader io.Reader) ([]byte, error) {
	var line []byte
	var buffer [1]byte
	for {
		n, err := reader.Read(buffer[:])
		if n > 0 {
			c := buffer[0]
			if c == '\n' {
				break
			}
			line = append(line, c)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	return bytes.TrimSuffix(line, []byte{'\r'}), nil
}

// ReadLineContext reads a line from the reader with trailing \r dropped,
// returning early when ctx is done. It reads one byte at a time so it never
// consumes bytes past the newline, which keeps a command's later prompts
// working when each line has its own call.
func ReadLineContext(ctx context.Context, reader io.Reader) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var line []byte
	var buffer [1]byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		type result struct {
			n   int
			err error
		}
		done := make(chan result, 1)
		go func() {
			n, err := reader.Read(buffer[:])
			done <- result{n: n, err: err}
		}()
		var res result
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res = <-done:
		}
		if res.n > 0 {
			c := buffer[0]
			if c == '\n' {
				break
			}
			line = append(line, c)
		}
		if res.err != nil {
			if errors.Is(res.err, io.EOF) {
				break
			}
			return nil, res.err
		}
	}
	return bytes.TrimSuffix(line, []byte{'\r'}), nil
}

type readResult struct {
	data []byte
	err  error
}

// contextReader makes a blocking reader cancellable by a context. Reads run in
// one background goroutine so a cancelled read returns without waiting for the
// underlying reader, which may be a pipe or terminal that never yields data.
type contextReader struct {
	ctx     context.Context
	r       io.Reader
	chunks  chan readResult
	pending []byte
	err     error
}

// NewContextReader returns a reader that stops reading when ctx is done. The
// background read starts on the first Read, so an unused reader never consumes
// input.
func NewContextReader(ctx context.Context, r io.Reader) io.Reader {
	if ctx == nil {
		ctx = context.Background()
	}
	return &contextReader{
		ctx: ctx,
		r:   r,
	}
}

func (cr *contextReader) readLoop(r io.Reader) {
	defer close(cr.chunks)
	for {
		buf := make([]byte, 32*1024)
		n, err := r.Read(buf)
		if n > 0 {
			select {
			case cr.chunks <- readResult{data: buf[:n]}:
			case <-cr.ctx.Done():
				return
			}
		}
		if err != nil {
			select {
			case cr.chunks <- readResult{err: err}:
			case <-cr.ctx.Done():
			}
			return
		}
	}
}

// Read implements io.Reader.
func (cr *contextReader) Read(p []byte) (int, error) {
	if cr.err != nil {
		return 0, cr.err
	}
	if cr.chunks == nil {
		if err := cr.ctx.Err(); err != nil {
			return 0, err
		}
		cr.chunks = make(chan readResult, 1)
		go cr.readLoop(cr.r)
	}
	for len(cr.pending) == 0 {
		select {
		case <-cr.ctx.Done():
			return 0, cr.ctx.Err()
		case res, ok := <-cr.chunks:
			if !ok {
				if err := cr.ctx.Err(); err != nil {
					return 0, err
				}
				return 0, io.EOF
			}
			cr.pending = res.data
			if res.err != nil {
				if len(cr.pending) == 0 {
					return 0, res.err
				}
				cr.err = res.err
			}
		}
	}
	n := copy(p, cr.pending)
	cr.pending = cr.pending[n:]
	return n, nil
}
