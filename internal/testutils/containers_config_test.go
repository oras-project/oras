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
	"path/filepath"
	"testing"
)

func TestIsolateContainersConfig(t *testing.T) {
	t.Setenv("HOME", "/original/home")
	t.Setenv("DOCKER_CONFIG", "/original/docker")
	t.Setenv("REGISTRY_AUTH_FILE", "/original/auth.json")
	if err := os.Unsetenv("XDG_CONFIG_HOME"); err != nil {
		t.Fatal(err)
	}

	restore, err := IsolateContainersConfig()
	if err != nil {
		t.Fatalf("IsolateContainersConfig() error = %v", err)
	}

	home := os.Getenv("HOME")
	if home == "/original/home" || home == "" {
		t.Fatalf("HOME = %q, want a temporary directory", home)
	}
	if _, err := os.Stat(home); err != nil { //nolint:gosec // G703: home is the temporary directory under test
		t.Errorf("temporary directory not created: %v", err)
	}
	if got, want := os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config"); got != want {
		t.Errorf("XDG_CONFIG_HOME = %q, want %q", got, want)
	}
	for _, name := range []string{"DOCKER_CONFIG", "REGISTRY_AUTH_FILE"} {
		if value, ok := os.LookupEnv(name); ok {
			t.Errorf("%s = %q, want it unset", name, value)
		}
	}

	restore()

	if got := os.Getenv("HOME"); got != "/original/home" {
		t.Errorf("HOME after restore = %q, want the original", got)
	}
	if got := os.Getenv("DOCKER_CONFIG"); got != "/original/docker" {
		t.Errorf("DOCKER_CONFIG after restore = %q, want the original", got)
	}
	if got := os.Getenv("REGISTRY_AUTH_FILE"); got != "/original/auth.json" {
		t.Errorf("REGISTRY_AUTH_FILE after restore = %q, want the original", got)
	}
	if value, ok := os.LookupEnv("XDG_CONFIG_HOME"); ok {
		t.Errorf("XDG_CONFIG_HOME after restore = %q, want it unset again", value)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) { //nolint:gosec // G703: as above
		t.Errorf("temporary directory still exists after restore: %v", err)
	}
}
