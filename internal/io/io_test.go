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

package io_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	iotest "oras.land/oras/internal/io"
)

func TestReadLine(t *testing.T) {
	type args struct {
		reader io.Reader
	}
	tests := []struct {
		name string
		args args
		want []byte
	}{
		{"empty line", args{strings.NewReader("")}, nil},
		{"LF", args{strings.NewReader("\n")}, nil},
		{"CR", args{strings.NewReader("\r")}, []byte("")},
		{"CRLF", args{strings.NewReader("\r\n")}, []byte("")},
		{"input", args{strings.NewReader("foo")}, []byte("foo")},
		{"input ended with LF", args{strings.NewReader("foo\n")}, []byte("foo")},
		{"input ended with CR", args{strings.NewReader("foo\r")}, []byte("foo")},
		{"input ended with CRLF", args{strings.NewReader("foo\r\n")}, []byte("foo")},
		{"input contains CR", args{strings.NewReader("foo\rbar")}, []byte("foo\rbar")},
		{"input contains LF", args{strings.NewReader("foo\nbar")}, []byte("foo")},
		{"input contains CRLF", args{strings.NewReader("foo\r\nbar")}, []byte("foo")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := iotest.ReadLine(tt.args.reader)
			if err != nil {
				t.Errorf("ReadLine() error = %v", err)
				return
			}
			if left, err := io.ReadAll(tt.args.reader); err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("Unexpected error in reading left: %v", err)
				}
				if len(left) != 0 || strings.ContainsAny(string(left), "\r\n") {
					t.Errorf("Unexpected character left in the reader: %q", left)
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ReadLine() = %v, want %v", got, tt.want)
			}
		})
	}
}

type mockReader struct{}

func (m *mockReader) Read(_ []byte) (n int, err error) {
	return 0, errors.New("mock error")
}

func TestReadLine_err(t *testing.T) {
	got, err := iotest.ReadLine(&mockReader{})
	if err == nil {
		t.Errorf("ReadLine() = %v, want error", got)
	}
}

type eofWithDataReader struct {
	data []byte
}

func (r *eofWithDataReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, io.EOF
	}
	return n, nil
}

func TestReadLine_DataWithEOF(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []byte
	}{
		{"single byte with EOF", "a", []byte("a")},
		{"final byte with EOF", "secret", []byte("secret")},
		{"trailing CR with EOF", "secret\r", []byte("secret")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := iotest.ReadLine(&eofWithDataReader{data: []byte(tt.input)})
			if err != nil {
				t.Fatalf("ReadLine() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ReadLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

type trackingReader struct {
	data    string
	reads   atomic.Int32
	started chan struct{}
}

func (r *trackingReader) Read(p []byte) (int, error) {
	r.reads.Add(1)
	if r.started != nil {
		select {
		case <-r.started:
		default:
			close(r.started)
		}
	}
	if r.data == "" {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestNewContextReader_DoesNotReadUntilRead(t *testing.T) {
	r := &trackingReader{data: "hello", started: make(chan struct{})}
	cr := iotest.NewContextReader(context.Background(), r)
	select {
	case <-r.started:
		t.Fatal("NewContextReader read from the input before Read was called")
	case <-time.After(50 * time.Millisecond):
	}
	got, err := io.ReadAll(cr)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(got) != "hello" {
		t.Errorf("ReadAll() = %q, want %q", got, "hello")
	}
}

func TestNewContextReader_CanceledBeforeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &trackingReader{data: "hello"}
	cr := iotest.NewContextReader(ctx, r)
	buf := make([]byte, 1)
	if _, err := cr.Read(buf); !errors.Is(err, context.Canceled) {
		t.Errorf("Read() error = %v, want %v", err, context.Canceled)
	}
	if got := r.reads.Load(); got != 0 {
		t.Errorf("input was read %d time(s) after cancellation, want 0", got)
	}
}
