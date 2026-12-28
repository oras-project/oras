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

package testutils

import (
	"os"
	"testing"
)

// SetUserCacheDir points [os.UserCacheDir] to a new temporary directory for the
// rest of the test and returns it.
func SetUserCacheDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)               // most Unix systems
	t.Setenv("HOME", dir)                         // macOS, if XDG_CACHE_HOME is not used
	t.Setenv("LocalAppData", dir)                 // Windows
	t.Setenv("ORAS_EXPERIMENTAL_PARTIAL_DIR", "") // would take precedence
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return cacheDir
}
