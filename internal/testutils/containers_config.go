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
	"runtime"
)

// IsolateContainersConfig keeps the tests of a package away from the
// containers configuration files of the machine that runs them, such as
// registries.conf, policy.json, certs.d and auth.json. A file there that is
// invalid or that rewrites a registry would otherwise fail or change tests
// that have nothing to do with it.
//
// It points the home and configuration directories at an empty temporary
// directory and clears the variables that name a credential file. The system
// directory (/etc/containers) cannot be moved on Linux and macOS. Call the
// returned function once the tests have run, since os.Exit skips deferred
// calls. Use it from TestMain, before any test reads a configuration.
func IsolateContainersConfig() (restore func(), err error) {
	dir, err := os.MkdirTemp("", "oras-containers-config-")
	if err != nil {
		return nil, err
	}
	set := map[string]string{
		"HOME":            dir,
		"USERPROFILE":     dir,
		"XDG_CONFIG_HOME": filepath.Join(dir, ".config"),
		"XDG_RUNTIME_DIR": filepath.Join(dir, "run"),
		"APPDATA":         filepath.Join(dir, "AppData"),
	}
	unset := []string{"DOCKER_CONFIG", "REGISTRY_AUTH_FILE"}
	if runtime.GOOS == "windows" {
		// ProgramData is the system directory on Windows.
		set["ProgramData"] = filepath.Join(dir, "ProgramData")
	}

	saved := make(map[string]*string)
	remember := func(name string) {
		if value, ok := os.LookupEnv(name); ok {
			saved[name] = &value
		} else {
			saved[name] = nil
		}
	}
	for name, value := range set {
		remember(name)
		if err := os.Setenv(name, value); err != nil {
			restoreEnv(saved)
			_ = os.RemoveAll(dir)
			return nil, err
		}
	}
	for _, name := range unset {
		remember(name)
		if err := os.Unsetenv(name); err != nil {
			restoreEnv(saved)
			_ = os.RemoveAll(dir)
			return nil, err
		}
	}
	return func() {
		restoreEnv(saved)
		_ = os.RemoveAll(dir)
	}, nil
}

// restoreEnv puts the saved values back. A nil value means the variable was
// not set.
func restoreEnv(saved map[string]*string) {
	for name, value := range saved {
		if value == nil {
			_ = os.Unsetenv(name)
		} else {
			_ = os.Setenv(name, *value)
		}
	}
}
