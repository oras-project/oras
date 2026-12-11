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
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func Test_runLogout_urlSchemeRejection(t *testing.T) {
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

			if err := cmd.Execute(); err == nil {
				t.Fatalf("logout error = nil, want error for %s", hostname)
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

func Test_runLogout_trailingSlashRejection(t *testing.T) {
	for _, hostname := range []string{
		"localhost:5000/",
		"https://localhost:5000/",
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

			if err := cmd.Execute(); err == nil {
				t.Fatalf("logout error = nil, want error for %s", hostname)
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
