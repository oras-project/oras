//go:build !windows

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
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestOpenReadonlyLayout_fifo(t *testing.T) {
	fifoPath := filepath.Join(t.TempDir(), "layout.fifo")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("syscall.Mkfifo() error = %v", err)
	}
	store, fi, err := OpenReadonlyLayout(t.Context(), fifoPath)
	if err == nil {
		t.Fatal("OpenReadonlyLayout() error = nil, want error for FIFO")
	}
	if store != nil {
		t.Errorf("OpenReadonlyLayout() store = %v, want nil", store)
	}
	if fi == nil {
		t.Fatal("OpenReadonlyLayout() fi = nil, want non-nil FileInfo")
	}
	if !strings.Contains(err.Error(), "must be a directory or a tar archive") {
		t.Errorf("OpenReadonlyLayout() error = %q, want substring %q", err.Error(), "must be a directory or a tar archive")
	}
}
