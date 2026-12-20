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
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oras-project/oras-go/v3/errdef"
)

func Test_loginAndLogout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if _, _, ok := r.BasicAuth(); !ok {
			w.Header().Set("Www-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	uri, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")

	login := loginCmd()
	login.SetContext(context.Background())
	login.SetArgs([]string{"--plain-http", "--registry-config", configPath, "-u", "user", "-p", "secret", uri.Host})
	if err := login.Execute(); err != nil {
		t.Fatalf("login error = %v", err)
	}
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("failed to read config: %v", err)
	}
	if !strings.Contains(string(content), uri.Host) {
		t.Fatalf("config %s does not contain credential for %q", content, uri.Host)
	}

	logout := logoutCmd()
	logout.SetContext(context.Background())
	logout.SetArgs([]string{"--registry-config", configPath, uri.Host})
	if err := logout.Execute(); err != nil {
		t.Fatalf("logout error = %v", err)
	}
	if content, err = os.ReadFile(configPath); err != nil {
		t.Fatalf("failed to read config: %v", err)
	}
	if strings.Contains(string(content), uri.Host) {
		t.Fatalf("config %s still contains credential for %q", content, uri.Host)
	}
}

func Test_runLogin_invalidRegistry(t *testing.T) {
	cmd := loginCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{"--registry-config", filepath.Join(t.TempDir(), "config.json"), "-u", "user", "-p", "secret", "invalid registry"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("login error = nil, want error")
	}
}

func Test_loginScopedReference(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  string
	}{
		{name: "default client"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.env != "" {
				t.Setenv(tt.env, "1")
			}
			var paths []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if r.URL.Path != "/v2/" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if _, _, ok := r.BasicAuth(); !ok {
					w.Header().Set("Www-Authenticate", `Basic realm="test"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()
			uri, err := url.Parse(ts.URL)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			configPath := filepath.Join(t.TempDir(), "config.json")
			scope := uri.Host + "/team/app"

			login := loginCmd()
			login.SetContext(context.Background())
			login.SetArgs([]string{"--plain-http", "--registry-config", configPath, "-u", "user", "-p", "secret", scope})
			if err := login.Execute(); err != nil {
				t.Fatalf("login error = %v", err)
			}
			keys := authKeys(t, configPath)
			if _, ok := keys[scope]; !ok {
				t.Fatalf("config keys = %v, want %q", keys, scope)
			}
			if _, ok := keys[uri.Host]; ok {
				t.Fatalf("config keys = %v, host credential was stored", keys)
			}
			for _, path := range paths {
				if path != "/v2/" {
					t.Fatalf("login requested %q, want only the registry base", path)
				}
			}

			logout := logoutCmd()
			logout.SetContext(context.Background())
			logout.SetArgs([]string{"--registry-config", configPath, scope})
			if err := logout.Execute(); err != nil {
				t.Fatalf("logout error = %v", err)
			}
			if keys = authKeys(t, configPath); len(keys) != 0 {
				t.Fatalf("config keys = %v, want none after logout", keys)
			}
		})
	}
}

func Test_loginScopedReferenceKeepsRegistryCredential(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if _, _, ok := r.BasicAuth(); !ok {
			w.Header().Set("Www-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	uri, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	scope := uri.Host + "/team"

	for _, target := range []string{uri.Host, scope} {
		login := loginCmd()
		login.SetContext(context.Background())
		login.SetArgs([]string{"--plain-http", "--registry-config", configPath, "-u", "user", "-p", "secret", target})
		if err := login.Execute(); err != nil {
			t.Fatalf("login %s error = %v", target, err)
		}
	}
	keys := authKeys(t, configPath)
	for _, want := range []string{uri.Host, scope} {
		if _, ok := keys[want]; !ok {
			t.Fatalf("config keys = %v, want %q", keys, want)
		}
	}

	logout := logoutCmd()
	logout.SetContext(context.Background())
	logout.SetArgs([]string{"--registry-config", configPath, scope})
	if err := logout.Execute(); err != nil {
		t.Fatalf("logout error = %v", err)
	}
	keys = authKeys(t, configPath)
	if _, ok := keys[scope]; ok {
		t.Fatalf("config keys = %v, scoped credential remains", keys)
	}
	if _, ok := keys[uri.Host]; !ok {
		t.Fatalf("config keys = %v, want the registry credential to remain", keys)
	}
}

func Test_runLogin_rejectsScope(t *testing.T) {
	tests := []struct {
		name    string
		target  string
		wantErr error
		wantMsg string
	}{
		{name: "tag", target: "localhost:5000/team:latest", wantErr: errdef.ErrInvalidReference, wantMsg: "tag or digest"},
		{name: "digest", target: "localhost:5000/team@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", wantErr: errdef.ErrInvalidReference, wantMsg: "tag or digest"},
		{name: "https with --plain-http", target: "https://example.com/team", wantErr: errdef.ErrInvalidReference, wantMsg: "conflicts with --plain-http"},
		{name: "docker.io path", target: "docker.io/library/alpine", wantErr: errdef.ErrUnsupported, wantMsg: "does not support path-scoped credentials"},
		{name: "registry-1.docker.io path", target: "registry-1.docker.io/library/alpine", wantErr: errdef.ErrUnsupported, wantMsg: "does not support path-scoped credentials"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := []string{"--registry-config", filepath.Join(t.TempDir(), "config.json"), "-u", "user", "-p", "secret"}
			if tt.name == "https with --plain-http" {
				args = append(args, "--plain-http")
			}
			cmd := loginCmd()
			cmd.SetContext(context.Background())
			cmd.SetArgs(append(args, tt.target))
			err := cmd.Execute()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("login error = %v, want %v", err, tt.wantErr)
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("login error = %v, want message containing %q", err, tt.wantMsg)
			}
		})
	}
}

func Test_loginURLScheme(t *testing.T) {
	newServer := func(t *testing.T, tlsServer bool) *httptest.Server {
		t.Helper()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v2/" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if _, _, ok := r.BasicAuth(); !ok {
				w.Header().Set("Www-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
		if tlsServer {
			return httptest.NewTLSServer(handler)
		}
		return httptest.NewServer(handler)
	}
	loginScope := func(t *testing.T, configPath, target string, extra ...string) {
		t.Helper()
		args := append([]string{"--registry-config", configPath, "-u", "user", "-p", "secret"}, extra...)
		args = append(args, target)
		login := loginCmd()
		login.SetContext(context.Background())
		login.SetArgs(args)
		if err := login.Execute(); err != nil {
			t.Fatalf("login %s error = %v", target, err)
		}
	}

	t.Run("http selects plain HTTP and stores the host", func(t *testing.T) {
		ts := newServer(t, false)
		defer ts.Close()
		uri, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		configPath := filepath.Join(t.TempDir(), "config.json")
		scope := uri.Host + "/team"
		loginScope(t, configPath, "http://"+scope)
		keys := authKeys(t, configPath)
		if _, ok := keys[scope]; !ok {
			t.Fatalf("config keys = %v, want %q", keys, scope)
		}
		if _, ok := keys["http://"+scope]; ok {
			t.Fatalf("config keys = %v, scheme was stored", keys)
		}
	})

	t.Run("https localhost uses TLS", func(t *testing.T) {
		ts := newServer(t, true)
		defer ts.Close()
		uri, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		configPath := filepath.Join(t.TempDir(), "config.json")
		scope := "localhost:" + uri.Port() + "/team"
		loginScope(t, configPath, "https://"+scope, "--insecure")
		if _, ok := authKeys(t, configPath)[scope]; !ok {
			t.Fatalf("config keys = %v, want %q", authKeys(t, configPath), scope)
		}
	})

	t.Run("https stores the credential without the scheme", func(t *testing.T) {
		ts := newServer(t, true)
		defer ts.Close()
		uri, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		configPath := filepath.Join(t.TempDir(), "config.json")
		scope := uri.Host + "/team"
		loginScope(t, configPath, "https://"+scope, "--insecure")
		if _, ok := authKeys(t, configPath)[scope]; !ok {
			t.Fatalf("config keys = %v, want %q", authKeys(t, configPath), scope)
		}
	})

	t.Run("scheme is case-insensitive", func(t *testing.T) {
		ts := newServer(t, false)
		defer ts.Close()
		uri, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		configPath := filepath.Join(t.TempDir(), "config.json")
		scope := uri.Host + "/team"
		loginScope(t, configPath, "HTTP://"+scope)
		if _, ok := authKeys(t, configPath)[scope]; !ok {
			t.Fatalf("config keys = %v, want %q", authKeys(t, configPath), scope)
		}
	})

	t.Run("uppercase https conflicts with --plain-http", func(t *testing.T) {
		cmd := loginCmd()
		cmd.SetContext(context.Background())
		cmd.SetArgs([]string{"--plain-http", "--registry-config", filepath.Join(t.TempDir(), "config.json"), "-u", "user", "-p", "secret", "HTTPS://example.com/team"})
		err := cmd.Execute()
		if !errors.Is(err, errdef.ErrInvalidReference) || err == nil || !strings.Contains(err.Error(), "conflicts with --plain-http") {
			t.Fatalf("login error = %v, want a --plain-http conflict", err)
		}
	})

	t.Run("oci is ignored", func(t *testing.T) {
		ts := newServer(t, false)
		defer ts.Close()
		uri, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		configPath := filepath.Join(t.TempDir(), "config.json")
		scope := uri.Host + "/team"
		loginScope(t, configPath, "oci://"+scope, "--plain-http")
		if _, ok := authKeys(t, configPath)[scope]; !ok {
			t.Fatalf("config keys = %v, want %q", authKeys(t, configPath), scope)
		}
	})

	t.Run("http conflicts with --plain-http=false", func(t *testing.T) {
		cmd := loginCmd()
		cmd.SetContext(context.Background())
		cmd.SetArgs([]string{"--plain-http=false", "--registry-config", filepath.Join(t.TempDir(), "config.json"), "-u", "user", "-p", "secret", "http://example.com/team"})
		err := cmd.Execute()
		if !errors.Is(err, errdef.ErrInvalidReference) || err == nil || !strings.Contains(err.Error(), "--plain-http=false") {
			t.Fatalf("login error = %v, want a --plain-http=false conflict", err)
		}
	})
}

func authKeys(t *testing.T, path string) map[string]struct{} {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read config: %v", err)
	}
	var cfg struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil {
		t.Fatalf("failed to parse config %s: %v", content, err)
	}
	keys := make(map[string]struct{}, len(cfg.Auths))
	for key := range cfg.Auths {
		keys[key] = struct{}{}
	}
	return keys
}

func Test_loginScheme(t *testing.T) {
	tests := map[string]string{
		"localhost:5000":         "",
		"localhost:5000/team":    "",
		"http://localhost:5000":  "http",
		"HTTP://localhost:5000":  "http",
		"Https://localhost:5000": "https",
		"HTTPS://localhost:5000": "https",
		"OCI://localhost:5000":   "oci",
		"ftp://localhost:5000":   "",
		"://localhost:5000":      "",
	}
	for raw, want := range tests {
		if got := loginScheme(raw); got != want {
			t.Errorf("loginScheme(%q) = %q, want %q", raw, got, want)
		}
	}
}
