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

package root

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/option"
)

func Test_runLogout_hostLevel(t *testing.T) {
	for _, enabled := range []string{"", "true"} {
		t.Run(enabled, func(t *testing.T) {
			t.Setenv(option.ContainersConfigEnv, enabled)
			const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				"localhost:5000",
			})

			if err := cmd.Execute(); err != nil {
				t.Fatalf("logout error = %v, want nil", err)
			}

			content, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(content), "localhost:5000") {
				t.Fatalf("config %s still contains credential for %q", content, "localhost:5000")
			}
		})
	}
}

func Test_runLogout_pathScoped(t *testing.T) {
	for _, enabled := range []string{"", "true"} {
		t.Run(enabled, func(t *testing.T) {
			t.Setenv(option.ContainersConfigEnv, enabled)
			const config = `{"auths":{"localhost:5000/hello":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				"localhost:5000/hello",
			})

			if err := cmd.Execute(); err != nil {
				t.Fatalf("logout error = %v, want nil", err)
			}

			content, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(content), "localhost:5000/hello") {
				t.Fatalf("config %s still contains credential for %q", content, "localhost:5000/hello")
			}
		})
	}
}

func Test_runLogout_missingHostCredential(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config",
		configPath,
		"localhost:5001",
	})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("logout error = nil, want error")
	}

	// Verify exact error message
	if !strings.Contains(err.Error(), "not logged into localhost:5001") {
		t.Fatalf("logout error = %q, want substring 'not logged into localhost:5001'", err.Error())
	}

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != config {
		t.Fatalf("config changed after rejected logout:\n%s", content)
	}
}

func Test_runLogout_missingScopedCredential(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const config = `{"auths":{"localhost:5000/hello":{"auth":"Ym9iOnNlY3JldA=="}}}`

	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config",
		configPath,
		"localhost:5000/team",
	})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("logout error = nil, want error")
	}

	// Verify exact error message
	if !strings.Contains(err.Error(), "not logged into localhost:5000/team") {
		t.Fatalf("logout error = %q, want substring 'not logged into localhost:5000/team'", err.Error())
	}

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != config {
		t.Fatalf("config changed after rejected logout:\n%s", content)
	}
}

func Test_runLogout_pathScopedUnsupportedRegistry(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled string
	}{
		{name: "default", enabled: ""},
		{name: "containers-config-enabled", enabled: "true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(option.ContainersConfigEnv, tt.enabled)
			const config = `{"auths":{"https://index.docker.io/v1/":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				"docker.io/team",
			})

			err := cmd.Execute()
			if err == nil {
				t.Fatal("logout error = nil, want error")
			}

			// Verify the same error remote.Logout returns for an unsupported
			// path-scoped credential.
			if !errors.Is(err, errdef.ErrUnsupported) {
				t.Fatalf("logout error = %v, want errdef.ErrUnsupported", err)
			}
			if !strings.Contains(err.Error(), `registry "docker.io" does not support path-scoped credentials`) {
				t.Fatalf("logout error = %q, want substring 'registry \"docker.io\" does not support path-scoped credentials'", err.Error())
			}

			content, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != config {
				t.Fatalf("config changed after rejected logout:\n%s", content)
			}
		})
	}
}

func Test_runLogout_preservesOtherCredentials(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "true")
	// Two credentials: host-level and scoped
	const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="},"localhost:5000/team":{"auth":"Ym9iOnNlY3JldA=="}}}`

	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	// Log out of host-level only
	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config",
		configPath,
		"localhost:5000",
	})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("logout error = %v, want nil", err)
	}

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	// Host-level credential should be removed (exact key)
	if strings.Contains(string(content), `"localhost:5000"`) {
		t.Fatalf("config %s still contains credential for %q", content, "localhost:5000")
	}
	// Scoped credential should be preserved
	if !strings.Contains(string(content), `"localhost:5000/team"`) {
		t.Fatalf("config %s no longer contains credential for %q", content, "localhost:5000/team")
	}
}

func Test_runLogout_preservesHostAndOtherScoped(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	// Three credentials: host-level, target scoped, other scoped
	const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="},"localhost:5000/team":{"auth":"Ym9iOnNlY3JldA=="},"localhost:5000/other":{"auth":"Ym9iOnNlY3JldA=="}}}`

	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	// Log out of scoped entry only (also with the feature flag unset).
	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config",
		configPath,
		"localhost:5000/team",
	})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("logout error = %v, want nil", err)
	}

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	// Target scoped credential should be removed (exact key).
	if strings.Contains(string(content), `"localhost:5000/team"`) {
		t.Fatalf("config %s still contains credential for %q", content, "localhost:5000/team")
	}
	// Host-level credential should be preserved.
	if !strings.Contains(string(content), `"localhost:5000"`) {
		t.Fatalf("config %s no longer contains credential for %q", content, "localhost:5000")
	}
	// Other scoped credential should be preserved.
	if !strings.Contains(string(content), `"localhost:5000/other"`) {
		t.Fatalf("config %s no longer contains credential for %q", content, "localhost:5000/other")
	}
}

func Test_runLogout_withoutRegistryConfig(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

	dockerDir := t.TempDir()
	configPath := filepath.Join(dockerDir, "config.json")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	// Default logout leaves configs nil. Point the docker store at a temp
	// file so the test does not read or delete a real credential.
	t.Setenv("DOCKER_CONFIG", dockerDir)

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{"localhost:5000"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("logout error = %v, want nil", err)
	}

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "localhost:5000") {
		t.Fatalf("config %s still contains credential for %q", content, "localhost:5000")
	}
}

func Test_runLogout_fallbackRegistryConfig(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const primary = `{"auths":{}}`
	const fallback = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

	dir := t.TempDir()
	primaryPath := filepath.Join(dir, "a.json")
	fallbackPath := filepath.Join(dir, "b.json")
	if err := os.WriteFile(primaryPath, []byte(primary), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fallbackPath, []byte(fallback), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config", primaryPath,
		"--registry-config", fallbackPath,
		"localhost:5000",
	})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("logout error = nil, want error")
	}
	if !strings.Contains(err.Error(), "not logged into localhost:5000") {
		t.Fatalf("logout error = %q, want substring 'not logged into localhost:5000'", err.Error())
	}

	gotPrimary, err := os.ReadFile(primaryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPrimary) != primary {
		t.Fatalf("primary config changed after rejected logout:\n%s", gotPrimary)
	}
	gotFallback, err := os.ReadFile(fallbackPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotFallback) != fallback {
		t.Fatalf("fallback config changed after rejected logout:\n%s", gotFallback)
	}
}

func Test_runLogout_invalidFallbackRegistryConfig(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const primary = `{"auths":{}}`
	const fallback = `not json`

	dir := t.TempDir()
	primaryPath := filepath.Join(dir, "a.json")
	fallbackPath := filepath.Join(dir, "b.json")
	if err := os.WriteFile(primaryPath, []byte(primary), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fallbackPath, []byte(fallback), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config", primaryPath,
		"--registry-config", fallbackPath,
		"localhost:5000",
	})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("logout error = nil, want error")
	}
	if strings.Contains(err.Error(), "not logged into") {
		t.Fatalf("logout error = %q, want the fallback config error", err.Error())
	}
	if !strings.Contains(err.Error(), fallbackPath) {
		t.Fatalf("logout error = %q, want path %q", err.Error(), fallbackPath)
	}

	gotPrimary, err := os.ReadFile(primaryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPrimary) != primary {
		t.Fatalf("primary config changed after rejected logout:\n%s", gotPrimary)
	}
	gotFallback, err := os.ReadFile(fallbackPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotFallback) != fallback {
		t.Fatalf("fallback config changed after rejected logout:\n%s", gotFallback)
	}
}

func Test_runLogout_primaryRegistryConfig(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const primary = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`
	const fallback = `{"auths":{"localhost:6000":{"auth":"Ym9iOnNlY3JldA=="}}}`

	dir := t.TempDir()
	primaryPath := filepath.Join(dir, "a.json")
	fallbackPath := filepath.Join(dir, "b.json")
	if err := os.WriteFile(primaryPath, []byte(primary), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fallbackPath, []byte(fallback), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config", primaryPath,
		"--registry-config", fallbackPath,
		"localhost:5000",
	})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("logout error = %v, want nil", err)
	}

	gotPrimary, err := os.ReadFile(primaryPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotPrimary), "localhost:5000") {
		t.Fatalf("primary config %s still contains credential for %q", gotPrimary, "localhost:5000")
	}
	gotFallback, err := os.ReadFile(fallbackPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotFallback) != fallback {
		t.Fatalf("fallback config changed:\n%s", gotFallback)
	}
}

func Test_runLogout_credentialInPrimaryAndFallback(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

	dir := t.TempDir()
	primaryPath := filepath.Join(dir, "a.json")
	fallbackPath := filepath.Join(dir, "b.json")
	if err := os.WriteFile(primaryPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fallbackPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := logoutCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{
		"--registry-config", primaryPath,
		"--registry-config", fallbackPath,
		"localhost:5000",
	})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("logout error = nil, want error")
	}
	if !strings.Contains(err.Error(), "fallback registry config "+fallbackPath) {
		t.Fatalf("logout error = %q, want the fallback config %q", err.Error(), fallbackPath)
	}

	gotPrimary, err := os.ReadFile(primaryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPrimary) != config {
		t.Fatalf("primary config changed after rejected logout:\n%s", gotPrimary)
	}
	gotFallback, err := os.ReadFile(fallbackPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotFallback) != config {
		t.Fatalf("fallback config changed after rejected logout:\n%s", gotFallback)
	}
}

func Test_runLogout_ignoresURLScheme(t *testing.T) {
	for _, hostname := range []string{
		"https://localhost:5000",
		"http://localhost:5000",
		"oci://localhost:5000",
	} {
		t.Run(hostname, func(t *testing.T) {
			const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				hostname,
			})

			if err := cmd.Execute(); err != nil {
				t.Fatalf("logout error = %v, want nil for %s", err, hostname)
			}

			assertCredentialRemoved(t, configPath, "localhost:5000")
		})
	}
}

func Test_runLogout_ignoresTrailingSlash(t *testing.T) {
	for _, hostname := range []string{
		"localhost:5000/",
		"https://localhost:5000/",
		"oci://localhost:5000/",
	} {
		t.Run(hostname, func(t *testing.T) {
			const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				hostname,
			})

			if err := cmd.Execute(); err != nil {
				t.Fatalf("logout error = %v, want nil for %s", err, hostname)
			}

			assertCredentialRemoved(t, configPath, "localhost:5000")
		})
	}
}

func Test_runLogout_rejectsUnsupportedURLScheme(t *testing.T) {
	for _, tt := range []struct {
		hostname string
		scheme   string
	}{
		{"ftp://localhost:5000", "ftp"},
		{"ftp://localhost:5000/team", "ftp"},
		{"://localhost:5000", ""},
	} {
		t.Run(tt.hostname, func(t *testing.T) {
			const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				tt.hostname,
			})

			err := cmd.Execute()
			if !errors.Is(err, errdef.ErrInvalidReference) {
				t.Fatalf("logout error = %v, want errdef.ErrInvalidReference", err)
			}
			if want := fmt.Sprintf("unsupported URL scheme %q", tt.scheme); !strings.Contains(err.Error(), want) {
				t.Fatalf("logout error = %q, want substring %q", err, want)
			}
			content, readErr := os.ReadFile(configPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(content) != config {
				t.Fatalf("config changed after rejected logout:\n%s", content)
			}
		})
	}
}

func Test_runLogout_rejectsRepeatedURLScheme(t *testing.T) {
	for _, hostname := range []string{
		"https://https://localhost:5000",
		"oci://oci://localhost:5000",
	} {
		t.Run(hostname, func(t *testing.T) {
			const config = `{"auths":{"localhost:5000":{"auth":"Ym9iOnNlY3JldA=="}}}`

			configPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{
				"--registry-config",
				configPath,
				hostname,
			})

			err := cmd.Execute()
			if !errors.Is(err, errdef.ErrInvalidReference) {
				t.Fatalf("logout error = %v, want errdef.ErrInvalidReference", err)
			}
			if want := "multiple URL schemes are not supported"; !strings.Contains(err.Error(), want) {
				t.Fatalf("logout error = %q, want substring %q", err, want)
			}
			content, readErr := os.ReadFile(configPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(content) != config {
				t.Fatalf("config changed after rejected logout:\n%s", content)
			}
		})
	}
}

func assertCredentialRemoved(t *testing.T, configPath, key string) {
	t.Helper()
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil {
		t.Fatalf("failed to unmarshal config %s: %v", content, err)
	}
	if _, ok := cfg.Auths[key]; ok {
		t.Fatalf("config %s still contains credential for %q", content, key)
	}
}

func Test_runLogout_printsRemovedCredential(t *testing.T) {
	t.Setenv(option.ContainersConfigEnv, "")
	tests := []struct {
		name string
		arg  string
		key  string
	}{
		{name: "host", arg: "localhost:5000", key: "localhost:5000"},
		{name: "scope", arg: "localhost:5000/team", key: "localhost:5000/team"},
		{name: "docker.io", arg: "docker.io", key: "https://index.docker.io/v1/"},
		{name: "registry-1.docker.io", arg: "registry-1.docker.io", key: "https://index.docker.io/v1/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.json")
			body := `{"auths":{` +
				`"` + tt.key + `":{"auth":"Ym9iOnNlY3JldA=="},` +
				`"localhost:6000":{"auth":"Ym9iOnNlY3JldA=="}}}`
			if err := os.WriteFile(configPath, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}

			var out strings.Builder
			cmd := logoutCmd()
			cmd.SetContext(context.Background())
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"--registry-config", configPath, tt.arg})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("logout error = %v", err)
			}
			want := "Removed login credentials for " + tt.key + "\n"
			if out.String() != want {
				t.Fatalf("stdout = %q, want %q", out.String(), want)
			}
			content, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(content), `"`+tt.key+`"`) {
				t.Fatalf("config %s still contains %q", content, tt.key)
			}
			if !strings.Contains(string(content), `"localhost:6000"`) {
				t.Fatalf("config %s dropped localhost:6000", content)
			}
		})
	}
}
