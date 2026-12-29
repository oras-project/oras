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
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	remoteconfig "github.com/oras-project/oras-go/v3/registry/remote/config"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"oras.land/oras/internal/logutil"
	"oras.land/oras/internal/logutil/logtest"
)

// useContainersConfig enables the containers configuration for the test and
// loads registries.conf from the given content, with every other config file
// pointed at a missing path.
func useContainersConfig(t *testing.T, registriesConf string) {
	t.Helper()
	t.Setenv(ContainersConfigEnv, "true")
	dir := t.TempDir()
	confPath := filepath.Join(dir, "registries.conf")
	if err := os.WriteFile(confPath, []byte(registriesConf), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	configs, err := remoteconfig.LoadConfigsWithOptions(remoteconfig.LoadConfigsOptions{
		DockerConfigPath:     missing,
		ContainersAuthPath:   missing,
		RegistriesConfigPath: confPath,
		PolicyConfigPath:     missing,
		RegistriesDPath:      missing,
		CertsDirPaths:        []string{missing},
	})
	if err != nil {
		t.Fatal(err)
	}
	setContainersConfigLoader(t, func() (*remoteconfig.Configs, error) { return configs, nil })
}

func setContainersConfigLoader(t *testing.T, loader func() (*remoteconfig.Configs, error)) {
	t.Helper()
	original := loadContainersConfigs
	loadContainersConfigs = loader
	t.Cleanup(func() { loadContainersConfigs = original })
}

func TestContainersConfigEnabled(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{"", false},
		{"0", false},
		{"false", false},
		{"not-a-bool", false},
		{"1", true},
		{"true", true},
		{"TRUE", true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Setenv(ContainersConfigEnv, tt.value)
			if got := containersConfigEnabled(); got != tt.want {
				t.Errorf("containersConfigEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

const rewriteRegistriesConf = `
[[registry]]
prefix = "alias.example/team"
location = "localhost:5000/real"
`

func TestRemote_NewRepository_containersConfigRewrite(t *testing.T) {
	useContainersConfig(t, rewriteRegistriesConf)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if got, want := repo.Reference().Registry, "localhost:5000"; got != want {
		t.Errorf("registry = %q, want %q", got, want)
	}
	if got, want := repo.Reference().Repository, "real/app"; got != want {
		t.Errorf("repository = %q, want %q", got, want)
	}
	if !repo.Registry.PlainHTTP {
		t.Error("PlainHTTP = false, want true for the rewritten localhost registry")
	}
	if !repo.SkipReferrersGC {
		t.Error("SkipReferrersGC = false, want true")
	}
}

func TestRemote_containersConfigWarningDedup(t *testing.T) {
	useContainersConfig(t, rewriteRegistriesConf)
	logger, hook := logtest.NewLogger(slog.LevelInfo)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, logger)
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	reg, err := opts.NewRegistry("localhost:5000", Common{}, logger)
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	warning := remote.Warning{WarningValue: remote.WarningValue{Code: 299, Agent: "-", Text: "foo"}}
	repo.Registry.HandleWarning(warning)
	reg.HandleWarning(warning)

	entries := hook.AllEntries()
	if len(entries) != 1 {
		t.Fatalf("got %d log entries, want 1: %v", len(entries), entries)
	}
	if got, want := entries[0].Data["registry"], "localhost:5000"; got != want {
		t.Errorf("registry = %v, want %v", got, want)
	}
}

func TestRemote_NewRepository_containersConfigDisabled(t *testing.T) {
	useContainersConfig(t, rewriteRegistriesConf)
	t.Setenv(ContainersConfigEnv, "")
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if got, want := repo.Reference().Registry, "alias.example"; got != want {
		t.Errorf("registry = %q, want %q: registries.conf must be ignored without %s", got, want, ContainersConfigEnv)
	}
}

func TestRemote_containersConfigBlocked(t *testing.T) {
	useContainersConfig(t, `
[[registry]]
location = "blocked.example"
blocked = true
`)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	if _, err := opts.NewRepository("blocked.example/app", Common{}, slog.New(slog.DiscardHandler)); !errors.Is(err, remoteconfig.ErrRegistryBlocked) {
		t.Errorf("NewRepository() error = %v, want %v", err, remoteconfig.ErrRegistryBlocked)
	}
	if _, err := opts.NewRegistry("blocked.example", Common{}, slog.New(slog.DiscardHandler)); !errors.Is(err, remoteconfig.ErrRegistryBlocked) {
		t.Errorf("NewRegistry() error = %v, want %v", err, remoteconfig.ErrRegistryBlocked)
	}
}

func TestRemote_NewRegistry_containersConfig(t *testing.T) {
	useContainersConfig(t, `
[[registry]]
location = "secure.example"
insecure = true
token-flow = "oauth2"
`)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	reg, err := opts.NewRegistry("secure.example", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	if got, want := reg.Reference.Registry, "secure.example"; got != want {
		t.Errorf("registry = %q, want %q", got, want)
	}
	if reg.Client == nil {
		t.Fatal("Client = nil")
	}
}

func TestRemote_NewRegistry_containersConfigInvalidTokenFlow(t *testing.T) {
	useContainersConfig(t, `
[[registry]]
location = "bad.example"
token-flow = "bogus"
`)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	if _, err := opts.NewRegistry("bad.example", Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "invalid token-flow") {
		t.Errorf("NewRegistry() error = %v, want invalid token-flow", err)
	}
}

func TestRemote_containersConfigLoadError(t *testing.T) {
	t.Setenv(ContainersConfigEnv, "1")
	wantErr := errors.New("bad registries.conf")
	setContainersConfigLoader(t, func() (*remoteconfig.Configs, error) { return nil, wantErr })
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	if _, err := opts.NewRepository("localhost:5000/app", Common{}, slog.New(slog.DiscardHandler)); !errors.Is(err, wantErr) {
		t.Errorf("NewRepository() error = %v, want %v", err, wantErr)
	}
	if _, err := opts.NewRegistry("localhost:5000", Common{}, slog.New(slog.DiscardHandler)); !errors.Is(err, wantErr) {
		t.Errorf("NewRegistry() error = %v, want %v", err, wantErr)
	}
}

// TestRemote_NewRepository_containersConfigResolve resolves a tag through an
// alias that registries.conf rewrites to a test registry, so the request must
// reach the rewritten location through the oras client, carrying --header.
func TestRemote_NewRepository_containersConfigResolve(t *testing.T) {
	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
	var gotHeader string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/real/app/manifests/v1" {
			http.NotFound(w, r)
			return
		}
		gotHeader = r.Header.Get("X-Test")
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Content-Length", fmt.Sprint(len(manifest)))
		w.Header().Set("Docker-Content-Digest", digest.FromString(manifest).String())
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(manifest))
		}
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
prefix = "alias.example/team"
location = "%s/real"
`, u.Host))
	opts := Remote{plainHTTP: plainHTTPEnabled, headerFlags: []string{"X-Test: value"}}
	if err := opts.parseCustomHeaders(); err != nil {
		t.Fatal(err)
	}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	desc, err := repo.Resolve(context.Background(), "v1")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if desc.Size != int64(len(manifest)) {
		t.Errorf("Resolve() size = %d, want %d", desc.Size, len(manifest))
	}
	if desc.Digest != digest.FromString(manifest) {
		t.Errorf("Resolve() digest = %s, want %s", desc.Digest, digest.FromString(manifest))
	}
	if strings.TrimSpace(gotHeader) != "value" {
		t.Errorf("X-Test header = %q, want %q", gotHeader, "value")
	}
}

func TestRegistryHostProperties_noRegistriesConf(t *testing.T) {
	props, err := registryHostProperties(&remoteconfig.Configs{}, properties.Reference{Registry: "example.com"})
	if err != nil {
		t.Fatalf("registryHostProperties() error = %v", err)
	}
	if props.Transport.Insecure || props.Attributes.TokenFlow != properties.TokenFlowDefault {
		t.Errorf("registryHostProperties() = %+v, want defaults", props)
	}
}

// useFullContainersConfig enables the containers configuration with every
// file present: registries.conf, auth.json, policy.json, registries.d and
// certs.d for host.
func useFullContainersConfig(t *testing.T, host, registriesConf string) {
	t.Helper()
	t.Setenv(ContainersConfigEnv, "true")
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	auth := base64.StdEncoding.EncodeToString([]byte("authuser:authpass"))
	opts := remoteconfig.LoadConfigsOptions{
		DockerConfigPath:     filepath.Join(dir, "missing"),
		ContainersAuthPath:   write("auth.json", fmt.Appendf(nil, `{"auths":{%q:{"auth":%q}}}`, host, auth)),
		RegistriesConfigPath: write("registries.conf", []byte(registriesConf)),
		PolicyConfigPath:     write("policy.json", []byte(`{"default":[{"type":"insecureAcceptAnything"}]}`)),
		RegistriesDPath:      filepath.Dir(write("registries.d/default.yaml", []byte("default-docker:\n  lookaside: file:///tmp/sigstore\n"))),
		CertsDirPaths:        []string{filepath.Join(dir, "certs.d")},
	}
	write(filepath.Join("certs.d", certsDirName(host), "ca.crt"), localhostServerCert)
	write(filepath.Join("certs.d", certsDirName(host), "client.cert"), localhostClientCert)
	write(filepath.Join("certs.d", certsDirName(host), "client.key"), testingKey(localhostClientKey))
	configs, err := remoteconfig.LoadConfigsWithOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	setContainersConfigLoader(t, func() (*remoteconfig.Configs, error) { return configs, nil })
}

func TestRemote_NewRepository_containersConfigFullStack(t *testing.T) {
	const host = "registry.example:5000"
	useFullContainersConfig(t, host, fmt.Sprintf(`
[[registry]]
location = %q
token-flow = "oauth2"
referrers-api = "unsupported"
`, host))
	ctx := context.Background()

	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository(host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if repo.Registry.Policy == nil {
		t.Error("Policy = nil, want the policy.json evaluator")
	}
	client, ok := repo.Registry.Client.(*auth.Client)
	if !ok {
		t.Fatalf("Client = %T, want *auth.Client", repo.Registry.Client)
	}
	if fetcher, ok := client.TokenFetcher.(*auth.CompositeTokenFetcher); !ok || !fetcher.StrictOAuth2 {
		t.Errorf("TokenFetcher = %#v, want a strict OAuth2 fetcher for token-flow = oauth2", client.TokenFetcher)
	}
	cred, err := client.CredentialFunc(ctx, properties.Resource{Registry: host})
	if err != nil {
		t.Fatalf("CredentialFunc() error = %v", err)
	}
	if cred.Username != "authuser" || cred.Password != "authpass" {
		t.Errorf("CredentialFunc() = %+v, want the auth.json credential", cred)
	}

	// --registry-config selects the credential files, so auth.json is skipped.
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts = Remote{plainHTTP: plainHTTPNotSpecified, Configs: []string{configPath}}
	repo, err = opts.NewRepository(host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	cred, err = repo.Registry.Client.(*auth.Client).CredentialFunc(ctx, properties.Resource{Registry: host})
	if err != nil {
		t.Fatalf("CredentialFunc() error = %v", err)
	}
	if !cred.IsEmpty() {
		t.Errorf("CredentialFunc() = %+v, want no credential with --registry-config", cred)
	}
}

func TestRemote_NewRegistry_containersConfigFullStack(t *testing.T) {
	const host = "registry.example:5000"
	useFullContainersConfig(t, host, fmt.Sprintf(`
[[registry]]
location = %q
token-flow = "distribution"
`, host))
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	reg, err := opts.NewRegistry(host, Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	client, ok := reg.Client.(*auth.Client)
	if !ok {
		t.Fatalf("Client = %T, want *auth.Client", reg.Client)
	}
	if fetcher, ok := client.TokenFetcher.(*auth.CompositeTokenFetcher); !ok || fetcher.StrictOAuth2 {
		t.Errorf("TokenFetcher = %#v, want the distribution-spec fetcher", client.TokenFetcher)
	}
}

func TestRemote_NewRepository_containersConfigInvalidReference(t *testing.T) {
	useContainersConfig(t, "")
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	if _, err := opts.NewRepository("localhost:5000/INVALID", Common{}, slog.New(slog.DiscardHandler)); !errors.Is(err, errdef.ErrInvalidReference) {
		t.Errorf("NewRepository() error = %v, want %v", err, errdef.ErrInvalidReference)
	}
}

// With the containers configuration, the source and the destination of one
// oras cp invocation must share the auth cache when they use the same
// credential, as they do without it.
func TestRemote_containersConfigSharesAuthCache(t *testing.T) {
	useContainersConfig(t, "")
	var unauthenticated atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			unauthenticated.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tags":["tag"]}`))
	}))
	defer server.Close()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	reference := "localhost:" + u.Port() + "/repo"

	common := Common{authCaches: newAuthCacheStore()}
	listTags := func(opts Remote) {
		t.Helper()
		opts.plainHTTP = plainHTTPNotSpecified
		repo, err := opts.NewRepository(reference, common, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		if err := repo.Tags(context.Background(), "", func([]string) error { return nil }); err != nil {
			t.Fatalf("Tags() error = %v", err)
		}
	}

	listTags(Remote{Username: "user", Secret: "password"})
	listTags(Remote{Username: "user", Secret: "password"})
	if got := unauthenticated.Load(); got != 1 {
		t.Errorf("unauthenticated requests = %d, want 1: the second client should reuse the auth cache", got)
	}
	listTags(Remote{Username: "other", Secret: "password"})
	if got := unauthenticated.Load(); got != 2 {
		t.Errorf("unauthenticated requests = %d, want 2: another credential must not reuse the auth cache", got)
	}

	opts := Remote{Username: "user", Secret: "password", plainHTTP: plainHTTPNotSpecified}
	if _, err := opts.NewRegistry("localhost:"+u.Port(), common, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	if opts.authCaches != common.authCaches {
		t.Error("NewRegistry did not bind the invocation's auth cache")
	}
}

// Each client scrubs only its own --header names. oras cp builds the source
// and the destination separately, so their debug logs do not share that list.
func TestRemote_containersConfigDebugScrubsOwnHeaders(t *testing.T) {
	useContainersConfig(t, "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tags":["tag"]}`))
	}))
	defer server.Close()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	reference := "localhost:" + u.Port() + "/repo"

	var log bytes.Buffer
	logger := slog.New(logutil.NewTextHandler(&log, slog.LevelDebug))

	fetch := func(headerName, value string) {
		t.Helper()
		opts := Remote{
			headerFlags: []string{headerName + ": " + value},
			plainHTTP:   plainHTTPNotSpecified,
		}
		if err := opts.parseCustomHeaders(); err != nil {
			t.Fatal(err)
		}
		repo, err := opts.NewRepository(reference, Common{Debug: true}, logger)
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		if err := repo.Tags(context.Background(), "", func([]string) error { return nil }); err != nil {
			t.Fatalf("Tags() error = %v", err)
		}
	}
	const sourceValue = "source-header-value"
	const destValue = "dest-header-value"
	fetch("X-Source-Header", sourceValue)
	fetch("X-Dest-Header", destValue)

	got := log.String()
	if strings.Contains(got, sourceValue) || strings.Contains(got, destValue) {
		t.Fatalf("debug log kept a --header value:\n%s", got)
	}
	if strings.Count(got, "*****") < 2 {
		t.Fatalf("debug log = %q, want both header values scrubbed", got)
	}
}

func TestRemote_containersConfigMissingClientCert(t *testing.T) {
	useContainersConfig(t, "")
	opts := Remote{
		CertFilePath: filepath.Join(t.TempDir(), "missing.pem"),
		KeyFilePath:  filepath.Join(t.TempDir(), "missing.key"),
		plainHTTP:    plainHTTPNotSpecified,
	}
	if _, err := opts.NewRepository("example.com/app", Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("NewRepository() error = nil, want a missing client certificate error")
	}
	if _, err := opts.NewRegistry("example.com", Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("NewRegistry() error = nil, want a missing client certificate error")
	}
}

func TestRemote_containersConfigResolveError(t *testing.T) {
	useContainersConfig(t, "")
	opts := Remote{resolveFlag: []string{"not-a-resolve-flag"}, plainHTTP: plainHTTPNotSpecified}
	if _, err := opts.NewRepository("localhost:5000/app", Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("NewRepository() error = nil, want a --resolve parse error")
	}
	if _, err := opts.NewRegistry("localhost:5000", Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("NewRegistry() error = nil, want a --resolve parse error")
	}
}

func TestRemote_containersConfigCredentialStoreError(t *testing.T) {
	useContainersConfig(t, "")
	invalidConfig := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(invalidConfig, []byte(`{invalid`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("empty CLI credential fails when the store cannot be opened", func(t *testing.T) {
		opts := Remote{Configs: []string{invalidConfig}, plainHTTP: plainHTTPNotSpecified}
		if _, err := opts.NewRepository("localhost:5000/app", Common{}, slog.New(slog.DiscardHandler)); err == nil {
			t.Fatal("NewRepository() error = nil, want the credential store error")
		}
		if _, err := opts.NewRegistry("localhost:5000", Common{}, slog.New(slog.DiscardHandler)); err == nil {
			t.Fatal("NewRegistry() error = nil, want the credential store error")
		}
	})

	t.Run("static CLI credential is kept for its host", func(t *testing.T) {
		opts := Remote{
			Username:  "cli-user",
			Secret:    "cli-pass",
			Configs:   []string{invalidConfig},
			plainHTTP: plainHTTPNotSpecified,
		}
		repo, err := opts.NewRepository("registry.example/app", Common{}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("NewRepository() error = %v, want nil when a static credential is set", err)
		}
		client := repo.Registry.Client.(*auth.Client)
		got, err := client.CredentialFunc(context.Background(), properties.Resource{Registry: "registry.example"})
		if err != nil {
			t.Fatalf("CredentialFunc(registry.example) error = %v", err)
		}
		if got.Username != "cli-user" || got.Password != "cli-pass" {
			t.Errorf("CredentialFunc(registry.example) = %+v, want the CLI credential", got)
		}
		got, err = client.CredentialFunc(context.Background(), properties.Resource{Registry: "other.example"})
		if err != nil {
			t.Fatalf("CredentialFunc(other.example) error = %v", err)
		}
		if !got.IsEmpty() {
			t.Errorf("CredentialFunc(other.example) = %+v, want an empty credential", got)
		}
	})

	t.Run("auth.json remains when the oras store cannot be opened", func(t *testing.T) {
		dockerDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(`{invalid`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DOCKER_CONFIG", dockerDir)
		const mirror = "mirror.example"
		useFullContainersConfig(t, mirror, "")
		opts := Remote{
			Username:  "cli-user",
			Secret:    "cli-pass",
			plainHTTP: plainHTTPNotSpecified,
		}
		repo, err := opts.NewRepository("registry.example/app", Common{}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		client := repo.Registry.Client.(*auth.Client)
		got, err := client.CredentialFunc(context.Background(), properties.Resource{Registry: "registry.example"})
		if err != nil {
			t.Fatalf("CredentialFunc(registry.example) error = %v", err)
		}
		if got.Username != "cli-user" || got.Password != "cli-pass" {
			t.Errorf("CredentialFunc(registry.example) = %+v, want the CLI credential", got)
		}
		got, err = client.CredentialFunc(context.Background(), properties.Resource{Registry: mirror})
		if err != nil {
			t.Fatalf("CredentialFunc(%s) error = %v", mirror, err)
		}
		if got.Username != "authuser" || got.Password != "authpass" {
			t.Errorf("CredentialFunc(%s) = %+v, want the auth.json credential", mirror, got)
		}
	})
}

func TestApplyPrimaryTransportFlags(t *testing.T) {
	opts := Remote{
		CACertFilePath: "ca.pem",
		CertFilePath:   "client.pem",
		Insecure:       true,
		headers: http.Header{
			"X-Test":  {"one", "two"},
			"X-Empty": nil,
		},
	}
	transport := &properties.Transport{
		CACerts:     []string{"certs.d/ca.crt"},
		Cert:        "certs.d/client.cert",
		Key:         "certs.d/client.key",
		HeaderFlags: map[string]string{"x-test": "preset", "X-Other": "kept"}, //nolint:staticcheck // SA1019: checks the deprecated field is cleared
	}
	opts.applyPrimaryTransportFlags(transport)
	if transport.CACert != "ca.pem" {
		t.Errorf("CACert = %q, want %q", transport.CACert, "ca.pem")
	}
	if len(transport.CACerts) != 1 || transport.CACerts[0] != "certs.d/ca.crt" {
		t.Errorf("CACerts = %v, want the certs.d CA kept", transport.CACerts)
	}
	if transport.Cert != "client.pem" || transport.Key != "" {
		t.Errorf("client certificate = %s / %s, want --cert-file to replace certs.d", transport.Cert, transport.Key)
	}
	if !transport.Insecure {
		t.Error("Insecure = false, want true")
	}
	if got, want := transport.Header["X-Test"], []string{"one", "two"}; !slices.Equal(got, want) {
		t.Errorf("Header[X-Test] = %q, want %q", got, want)
	}
	if _, ok := transport.HeaderFlags["x-test"]; ok { //nolint:staticcheck // SA1019: checks the deprecated field is cleared
		t.Error("HeaderFlags contains x-test, want the entry replaced by the --header flag")
	}
	if got := transport.HeaderFlags["X-Other"]; got != "kept" { //nolint:staticcheck // SA1019: checks the deprecated field is kept
		t.Errorf("HeaderFlags[X-Other] = %q, want an unrelated entry kept", got)
	}
	if got := transport.Header.Values("X-Empty"); len(got) != 0 {
		t.Errorf("Header[X-Empty] = %q, want no values", got)
	}
}

func TestRemote_containersRegistryConfigWithoutEnv(t *testing.T) {
	useContainersConfig(t, rewriteRegistriesConf)
	t.Setenv(ContainersConfigEnv, "")
	opts := Remote{containersRegistryConfig: true, plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if got, want := repo.Reference().Registry, "localhost:5000"; got != want {
		t.Errorf("registry = %q, want %q: backup/restore must read registries.conf without %s", got, want, ContainersConfigEnv)
	}
}

func TestRemote_insecureRegistryFallsBackToPlainHTTP(t *testing.T) {
	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/app/manifests/v1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Content-Length", fmt.Sprint(len(manifest)))
		w.Header().Set("Docker-Content-Digest", digest.FromString(manifest).String())
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(manifest))
		}
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = %q
insecure = true
`, u.Host))
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository(u.Host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if !repo.Registry.PlainHTTP {
		t.Fatal("PlainHTTP = false, want registries.conf insecure to fall back to HTTP")
	}
	if _, err := repo.Resolve(context.Background(), "v1"); err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
}

func TestRemote_insecureRegistryKeepsHTTPS(t *testing.T) {
	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/app/manifests/v1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Content-Length", fmt.Sprint(len(manifest)))
		w.Header().Set("Docker-Content-Digest", digest.FromString(manifest).String())
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(manifest))
		}
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = %q
insecure = true
`, u.Host))
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository(u.Host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if repo.Registry.PlainHTTP {
		t.Fatal("PlainHTTP = true, want registries.conf insecure to keep HTTPS when TLS succeeds")
	}
	if _, err := repo.Resolve(context.Background(), "v1"); err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
}

func TestRemote_plainHTTPDoesNotApplyToMirrors(t *testing.T) {
	useContainersConfig(t, `
[[registry]]
location = "primary.example"

[[registry.mirror]]
location = "mirror.example"
`)
	opts := Remote{plainHTTP: plainHTTPEnabled}
	props := repositoryProperties(t, "primary.example/app")
	if _, err := opts.configuredClientBuilder(props, Common{}, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatalf("configuredClientBuilder() error = %v", err)
	}
	if !props.Transport.PlainHTTP {
		t.Fatal("primary PlainHTTP = false, want --plain-http")
	}
	if len(props.Mirrors) != 1 {
		t.Fatalf("mirrors = %d, want 1", len(props.Mirrors))
	}
	if props.Mirrors[0].Transport.PlainHTTP {
		t.Fatal("mirror PlainHTTP = true, want --plain-http to stay on the primary registry")
	}
}

func TestRemote_localhostMirrorKeepsPlainHTTP(t *testing.T) {
	useContainersConfig(t, `
[[registry]]
location = "primary.example"

[[registry.mirror]]
location = "localhost:5000"
`)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	props := repositoryProperties(t, "primary.example/app")
	if _, err := opts.configuredClientBuilder(props, Common{}, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatalf("configuredClientBuilder() error = %v", err)
	}
	if props.Transport.PlainHTTP {
		t.Fatal("primary PlainHTTP = true, want HTTPS for a non-localhost registry")
	}
	if len(props.Mirrors) != 1 {
		t.Fatalf("mirrors = %d, want 1", len(props.Mirrors))
	}
	if !props.Mirrors[0].Transport.PlainHTTP {
		t.Fatal("mirror PlainHTTP = false, want localhost auto-detection")
	}
}

func TestRemote_insecureMirrorFallsBackToPlainHTTP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = "primary.example"

[[registry.mirror]]
location = %q
insecure = true
`, u.Host))
	opts := Remote{plainHTTP: plainHTTPEnabled}
	props := repositoryProperties(t, "primary.example/app")
	if _, err := opts.configuredClientBuilder(props, Common{}, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatalf("configuredClientBuilder() error = %v", err)
	}
	if len(props.Mirrors) != 1 {
		t.Fatalf("mirrors = %d, want 1", len(props.Mirrors))
	}
	if !props.Mirrors[0].Transport.PlainHTTP {
		t.Fatal("mirror PlainHTTP = false, want registries.conf insecure to fall back to HTTP")
	}
}

func TestProbeInsecurePlainHTTP_handshakeFailureKeepsHTTPS(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}()

	if probeInsecurePlainHTTP((&net.Dialer{}).DialContext, nil, ln.Addr().String()) {
		t.Fatal("probeInsecurePlainHTTP() = true, want HTTPS when the TLS handshake fails without a plaintext reply")
	}
}

func TestProbeInsecurePlainHTTP_plaintextFallsBackToHTTP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !probeInsecurePlainHTTP((&net.Dialer{}).DialContext, nil, u.Host) {
		t.Fatal("probeInsecurePlainHTTP() = false, want HTTP for a plaintext reply")
	}
}

func TestProbeInsecurePlainHTTP_tlsKeepsHTTPS(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if probeInsecurePlainHTTP((&net.Dialer{}).DialContext, nil, u.Host) {
		t.Fatal("probeInsecurePlainHTTP() = true, want HTTPS when TLS succeeds")
	}
}

func TestProbeInsecurePlainHTTP_noPortFallsBackToHTTPOnPort80(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v2/" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(status)
			}))
			defer ts.Close()
			u, err := url.Parse(ts.URL)
			if err != nil {
				t.Fatal(err)
			}
			if !probeInsecurePlainHTTP(dialNoPortHTTPSOrHTTP("", u.Host), nil, "registry.test") {
				t.Fatalf("probeInsecurePlainHTTP() = false, want HTTP when 443 is refused and /v2/ returns %d on port 80", status)
			}
		})
	}
}

func TestProbeInsecurePlainHTTP_noPortKeepsHTTPSWhenPort80IsNotARegistry(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if probeInsecurePlainHTTP(dialNoPortHTTPSOrHTTP("", u.Host), nil, "registry.test") {
		t.Fatal("probeInsecurePlainHTTP() = true, want HTTPS when port 80 is not a registry")
	}
}

func TestProbeInsecurePlainHTTP_noPortKeepsHTTPSWhenPort80IsDown(t *testing.T) {
	if probeInsecurePlainHTTP(dialNoPortHTTPSOrHTTP("", ""), nil, "registry.test") {
		t.Fatal("probeInsecurePlainHTTP() = true, want HTTPS when 443 and port 80 are both unreachable")
	}
}

func TestProbeInsecurePlainHTTP_noPortKeepsHTTPSWhenTLSSucceeds(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer tlsServer.Close()
	tlsURL, err := url.Parse(tlsServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer httpServer.Close()
	httpURL, err := url.Parse(httpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	if probeInsecurePlainHTTP(dialNoPortHTTPSOrHTTP(tlsURL.Host, httpURL.Host), nil, "registry.test") {
		t.Fatal("probeInsecurePlainHTTP() = true, want HTTPS when TLS on 443 succeeds")
	}
}

func TestProbeInsecurePlainHTTP_explicitPortDoesNotTryPort80(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if probeInsecurePlainHTTP(dialNoPortHTTPSOrHTTP("", u.Host), nil, "registry.test:443") {
		t.Fatal("probeInsecurePlainHTTP() = true, want HTTPS when the reference names port 443")
	}
}

// dialNoPortHTTPSOrHTTP maps a no-port registry probe: :443 to httpsAddr and
// :80 to httpAddr. An empty address refuses that port.
func dialNoPortHTTPSOrHTTP(httpsAddr, httpAddr string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		var target string
		switch port {
		case "443":
			target = httpsAddr
		case "80":
			target = httpAddr
		default:
			return nil, fmt.Errorf("unexpected dial %s", address)
		}
		if target == "" {
			return nil, errors.New("connection refused")
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
}

// probeProxy is an HTTP proxy for the insecure probe tests. It maps registry
// addresses to test servers and answers failStatus for CONNECT to any other.
type probeProxy struct {
	tunnels    map[string]string
	failStatus int
	http       map[string]http.HandlerFunc
	requests   atomic.Int32
}

func (p *probeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.requests.Add(1)
	if r.Method != http.MethodConnect {
		if handler, ok := p.http[r.Host]; ok {
			handler(w, r)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	target, ok := p.tunnels[r.Host]
	if !ok {
		w.WriteHeader(p.failStatus)
		return
	}
	upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", target)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	w.WriteHeader(http.StatusOK)
	downstream, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer downstream.Close()
	go func() {
		_, _ = io.Copy(upstream, rw)
	}()
	_, _ = io.Copy(downstream, upstream)
}

func TestRemote_probeInsecurePlainHTTP_proxy(t *testing.T) {
	registry := func(http.ResponseWriter, *http.Request) {}
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(registry))
	defer tlsServer.Close()
	httpServer := httptest.NewServer(http.HandlerFunc(registry))
	defer httpServer.Close()
	certServer := httptest.NewUnstartedServer(http.HandlerFunc(registry))
	certServer.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	certServer.StartTLS()
	defer certServer.Close()
	// interceptor stands for a proxy that ends TLS itself and reports in the
	// tunnel that it cannot reach the registry.
	interceptor := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer interceptor.Close()
	tlsAddr := tlsServer.Listener.Addr().String()
	httpAddr := httpServer.Listener.Addr().String()

	both, httpsOnly, httpOnly := []string{"https", "http"}, []string{"https"}, []string{"http"}
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	tests := []struct {
		name     string
		registry string
		// proxied names the schemes that use the proxy.
		proxied []string
		proxy   *probeProxy
		// direct maps addresses reachable without the proxy. An empty target
		// never answers, and any other address is refused.
		direct map[string]string
		// slow delays direct connections until the proxy has been asked.
		slow bool
		want bool
		// unused means that the direct answer is enough.
		unused bool
	}{
		{
			name:     "HTTPS through the proxy wins over a direct HTTP answer",
			registry: "registry.test:5000",
			proxied:  both,
			proxy:    &probeProxy{tunnels: map[string]string{"registry.test:5000": tlsAddr}},
			direct:   map[string]string{"registry.test:5000": httpAddr},
			want:     false,
		},
		{
			name:     "HTTP registry behind the proxy",
			registry: "registry.test:5000",
			proxied:  both,
			proxy: &probeProxy{
				tunnels: map[string]string{"registry.test:5000": httpAddr},
				http:    map[string]http.HandlerFunc{"registry.test:5000": status(http.StatusUnauthorized)},
			},
			want: true,
		},
		{
			name:     "HTTP registry behind a proxy that allows CONNECT only to 443",
			registry: "registry.test:5000",
			proxied:  both,
			proxy: &probeProxy{
				failStatus: http.StatusForbidden,
				http:       map[string]http.HandlerFunc{"registry.test:5000": registry},
			},
			want: true,
		},
		{
			name:     "HTTPS registry that requires a client certificate",
			registry: "registry.test:5000",
			proxied:  both,
			proxy:    &probeProxy{tunnels: map[string]string{"registry.test:5000": certServer.Listener.Addr().String()}},
			direct:   map[string]string{"registry.test:5000": httpAddr},
			want:     false,
		},
		{
			name:     "TLS error page of the proxy keeps the direct HTTP answer",
			registry: "registry.test:5000",
			proxied:  both,
			proxy:    &probeProxy{tunnels: map[string]string{"registry.test:5000": interceptor.Listener.Addr().String()}},
			direct:   map[string]string{"registry.test:5000": httpAddr},
			want:     true,
		},
		{
			name:     "HTTP registry on port 80 behind the proxy",
			registry: "registry.test",
			proxied:  both,
			proxy: &probeProxy{
				failStatus: http.StatusServiceUnavailable,
				http:       map[string]http.HandlerFunc{"registry.test:80": registry},
			},
			want: true,
		},
		{
			name:     "redirect on port 80 is not a registry",
			registry: "registry.test",
			proxied:  both,
			proxy: &probeProxy{
				failStatus: http.StatusServiceUnavailable,
				http: map[string]http.HandlerFunc{
					"registry.test:80": http.RedirectHandler("http://other.test/v2/", http.StatusFound).ServeHTTP,
					"other.test":       registry,
				},
			},
			want: false,
		},
		{
			name:     "refused CONNECT to 443 is not an HTTP answer",
			registry: "registry.test",
			proxied:  both,
			proxy: &probeProxy{
				failStatus: http.StatusForbidden,
				http:       map[string]http.HandlerFunc{"registry.test:80": registry},
			},
			want: false,
		},
		{
			name:     "plaintext in the tunnel that is not a registry",
			registry: "registry.test:5000",
			proxied:  both,
			proxy: &probeProxy{
				tunnels: map[string]string{"registry.test:5000": httpAddr},
				http:    map[string]http.HandlerFunc{"registry.test:5000": status(http.StatusProxyAuthRequired)},
			},
			want: false,
		},
		{
			name:     "direct HTTP answer is enough with an HTTPS proxy only",
			registry: "registry.test:5000",
			proxied:  httpsOnly,
			proxy:    &probeProxy{tunnels: map[string]string{"registry.test:5000": tlsAddr}},
			direct:   map[string]string{"registry.test:5000": httpAddr},
			want:     true,
			unused:   true,
		},
		{
			name:     "HTTPS proxy only with a direct route that never answers",
			registry: "registry.test",
			proxied:  httpsOnly,
			proxy:    &probeProxy{tunnels: map[string]string{"registry.test:443": tlsAddr}},
			direct:   map[string]string{"registry.test:443": "", "registry.test:80": httpAddr},
			want:     false,
		},
		{
			name:     "HTTPS proxy only with a failing proxy and a slow direct route",
			registry: "registry.test",
			proxied:  httpsOnly,
			proxy:    &probeProxy{failStatus: http.StatusServiceUnavailable},
			direct:   map[string]string{"registry.test:443": tlsAddr, "registry.test:80": httpAddr},
			slow:     true,
			want:     false,
		},
		{
			name:     "refused CONNECT keeps the direct HTTP answer on port 80",
			registry: "registry.test",
			proxied:  both,
			proxy:    &probeProxy{failStatus: http.StatusForbidden},
			direct:   map[string]string{"registry.test:80": httpAddr},
			want:     true,
		},
		{
			name:     "refused CONNECT keeps the direct HTTPS answer",
			registry: "registry.test",
			proxied:  both,
			proxy:    &probeProxy{failStatus: http.StatusBadGateway},
			direct:   map[string]string{"registry.test:443": tlsAddr, "registry.test:80": httpAddr},
			want:     false,
		},
		{
			name:     "HTTP proxy only",
			registry: "registry.test",
			proxied:  httpOnly,
			proxy:    &probeProxy{http: map[string]http.HandlerFunc{"registry.test:80": registry}},
			want:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxy := httptest.NewServer(tt.proxy)
			defer proxy.Close()
			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			proxies := make(map[string]*url.URL)
			for _, scheme := range tt.proxied {
				proxies[scheme] = proxyURL
			}
			withDefaultTransport(t, func(transport *http.Transport) {
				transport.Proxy = func(r *http.Request) (*url.URL, error) {
					return proxies[r.URL.Scheme], nil
				}
				transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
					if address != proxyURL.Host {
						for tt.slow && tt.proxy.requests.Load() == 0 && ctx.Err() == nil {
							time.Sleep(time.Millisecond)
						}
						target, ok := tt.direct[address]
						if !ok {
							return nil, errors.New("connection refused")
						}
						if target == "" {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						address = target
					}
					return (&net.Dialer{}).DialContext(ctx, network, address)
				}
			})
			if got := (&Remote{}).probeInsecurePlainHTTP(tt.registry); got != tt.want {
				t.Errorf("probeInsecurePlainHTTP(%q) = %v, want %v", tt.registry, got, tt.want)
			}
			if used := tt.proxy.requests.Load() != 0; used == tt.unused {
				t.Errorf("probe used the proxy = %v, want %v", used, !tt.unused)
			}
		})
	}
}

// newSOCKSProxy starts a SOCKS5 proxy that maps registry addresses to test
// servers and refuses any other address.
func newSOCKSProxy(t *testing.T, targets map[string]string) *url.URL {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	serve := func(conn net.Conn) {
		defer conn.Close()
		// greeting: version, number of methods, methods
		header := make([]byte, 2)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		if _, err := io.CopyN(io.Discard, conn, int64(header[1])); err != nil {
			return
		}
		_, _ = conn.Write([]byte{5, 0})
		// request: version, command, reserved, domain type, length, name, port
		request := make([]byte, 5)
		if _, err := io.ReadFull(conn, request); err != nil {
			return
		}
		address := make([]byte, int(request[4])+2)
		if _, err := io.ReadFull(conn, address); err != nil {
			return
		}
		name, port := address[:request[4]], address[request[4]:]
		target := targets[fmt.Sprintf("%s:%d", name, int(port[0])<<8|int(port[1]))]
		upstream, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", target)
		if target == "" || err != nil {
			_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0}) // connection refused
			return
		}
		defer upstream.Close()
		_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		go func() { _, _ = io.Copy(upstream, conn) }()
		_, _ = io.Copy(conn, upstream)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return &url.URL{Scheme: "socks5", Host: ln.Addr().String()}
}

func TestRemote_probeInsecurePlainHTTP_socksProxy(t *testing.T) {
	registry := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	tlsServer := httptest.NewTLSServer(registry)
	defer tlsServer.Close()
	httpServer := httptest.NewServer(registry)
	defer httpServer.Close()
	otherServer := httptest.NewServer(http.NotFoundHandler())
	defer otherServer.Close()
	tlsAddr, httpAddr := tlsServer.Listener.Addr().String(), httpServer.Listener.Addr().String()

	tests := []struct {
		name     string
		registry string
		targets  map[string]string
		want     bool
	}{
		{"HTTP registry on port 80", "registry.test", map[string]string{"registry.test:80": httpAddr}, true},
		{"HTTP registry with a port", "registry.test:5000", map[string]string{"registry.test:5000": httpAddr}, true},
		{"HTTPS registry", "registry.test", map[string]string{"registry.test:443": tlsAddr, "registry.test:80": httpAddr}, false},
		{"port 443 that fails TLS", "registry.test", map[string]string{"registry.test:443": otherServer.Listener.Addr().String(), "registry.test:80": httpAddr}, false},
		{"port 80 that is not a registry", "registry.test", map[string]string{"registry.test:80": otherServer.Listener.Addr().String()}, false},
		{"unreachable registry", "registry.test", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxyURL := newSOCKSProxy(t, tt.targets)
			withDefaultTransport(t, func(transport *http.Transport) {
				transport.Proxy = http.ProxyURL(proxyURL)
				transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
					if address != proxyURL.Host {
						return nil, errors.New("connection refused")
					}
					return (&net.Dialer{}).DialContext(ctx, network, address)
				}
			})
			if got := (&Remote{}).probeInsecurePlainHTTP(tt.registry); got != tt.want {
				t.Errorf("probeInsecurePlainHTTP(%q) = %v, want %v", tt.registry, got, tt.want)
			}
		})
	}
}

func TestRemote_probeInsecurePlainHTTP_proxyConnectHeader(t *testing.T) {
	registry := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	tlsServer := httptest.NewTLSServer(registry)
	defer tlsServer.Close()
	httpServer := httptest.NewServer(registry)
	defer httpServer.Close()
	header := http.Header{"Proxy-Authorization": {"Bearer token"}}

	tests := []struct {
		name  string
		setup func(*http.Transport)
		want  bool
	}{
		// Without the header the proxy answers 407 and the direct HTTP answer decides.
		{"no header", func(*http.Transport) {}, true},
		{"ProxyConnectHeader", func(transport *http.Transport) {
			transport.ProxyConnectHeader = header
		}, false},
		{"GetProxyConnectHeader", func(transport *http.Transport) {
			transport.GetProxyConnectHeader = func(context.Context, *url.URL, string) (http.Header, error) {
				return header, nil
			}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tunnel := &probeProxy{tunnels: map[string]string{"registry.test:5000": tlsServer.Listener.Addr().String()}}
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proxy-Authorization") != "Bearer token" {
					w.WriteHeader(http.StatusProxyAuthRequired)
					return
				}
				tunnel.ServeHTTP(w, r)
			}))
			defer proxy.Close()
			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			withDefaultTransport(t, func(transport *http.Transport) {
				transport.Proxy = http.ProxyURL(proxyURL)
				transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
					if address != proxyURL.Host {
						address = httpServer.Listener.Addr().String()
					}
					return (&net.Dialer{}).DialContext(ctx, network, address)
				}
				tt.setup(transport)
			})
			if got := (&Remote{}).probeInsecurePlainHTTP("registry.test:5000"); got != tt.want {
				t.Errorf("probeInsecurePlainHTTP() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInsecureProbeAddress(t *testing.T) {
	tests := []struct {
		registry string
		want     string
	}{
		{"registry.example", "registry.example:443"},
		{"registry.example:5000", "registry.example:5000"},
		{"[::1]", "[::1]:443"},
		{"[::1]:5000", "[::1]:5000"},
		{"::1", "[::1]:443"},
	}
	for _, tt := range tests {
		if got := insecureProbeAddress(tt.registry); got != tt.want {
			t.Errorf("insecureProbeAddress(%q) = %q, want %q", tt.registry, got, tt.want)
		}
	}
}

func TestRemote_insecureRegistryClientCertRequiredKeepsHTTPS(t *testing.T) {
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	ts.StartTLS()
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = %q
insecure = true
`, u.Host))
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository(u.Host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if repo.Registry.PlainHTTP {
		t.Fatal("PlainHTTP = true, want HTTPS when the TLS server requires a client certificate")
	}
}

func repositoryProperties(t *testing.T, reference string) *properties.Registry {
	t.Helper()
	configs, err := loadContainersConfigs()
	if err != nil {
		t.Fatal(err)
	}
	props, err := configs.RegistryProperties(reference)
	if err != nil {
		t.Fatal(err)
	}
	return props
}

func TestRemote_UseContainersRegistryConfigFlags(t *testing.T) {
	opts := Remote{}
	opts.UseContainersRegistryConfig()
	cmd := &cobra.Command{Use: "backup"}
	opts.ApplyFlags(cmd.Flags())
	for _, name := range []string{"registry-config", "resolve", "tls-key-exchange"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("flag --%s is not registered", name)
		}
	}
	if err := cmd.Flags().Parse([]string{"--plain-http"}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := opts.Parse(cmd); err == nil || !strings.Contains(err.Error(), "oras login") {
		t.Fatalf("Parse() error = %v, want a removed-flag error", err)
	}
}

func TestRemote_insecureFlagFallsBackToPlainHTTP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = %q
`, u.Host))
	var warnings bytes.Buffer
	opts := Remote{Insecure: true, plainHTTP: plainHTTPNotSpecified, warnOut: &warnings}
	repo, err := opts.NewRepository(u.Host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if !repo.Registry.PlainHTTP {
		t.Fatal("PlainHTTP = false, want --insecure to fall back to HTTP for a host registries.conf does not mark insecure")
	}
	if !strings.Contains(warnings.String(), u.Host) {
		t.Errorf("warnings = %q, want a downgrade warning naming %s", warnings.String(), u.Host)
	}
}

// A host that registries.conf already marks insecure falls back to plain HTTP
// and sends its credentials without --insecure. Adding --insecure changes
// nothing for it, so it is not a downgrade: no warning, and credentials are
// still sent.
func TestRemote_insecureFlagOnConfiguredInsecureHostSendsCredentials(t *testing.T) {
	const user, pass = "conf-user", "conf-pass"
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			gotAuth = auth
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tags":["tag"]}`))
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	host := serverHost(t, ts) // 127.0.0.1:<port>, not localhost

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = %q
insecure = true
`, host))
	var warnings bytes.Buffer
	opts := Remote{Insecure: true, Username: user, Secret: pass, plainHTTP: plainHTTPNotSpecified, warnOut: &warnings}
	repo, err := opts.NewRepository(host+"/app", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v, want credentials allowed for a host registries.conf marks insecure", err)
	}
	if !repo.Registry.PlainHTTP {
		t.Fatal("PlainHTTP = false, want registries.conf insecure to fall back to HTTP")
	}
	if err := repo.Tags(context.Background(), "", func([]string) error { return nil }); err != nil {
		t.Fatalf("listing tags: %v", err)
	}
	if gotAuth == "" {
		t.Error("registry received no Authorization for a host registries.conf marks insecure")
	}
	if warnings.Len() != 0 {
		t.Errorf("warning = %q, want none for a host registries.conf marks insecure", warnings.String())
	}
}

func TestRemote_explicitHTTPSNeverFallsBackToPlainHTTP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	useContainersConfig(t, fmt.Sprintf(`
[[registry]]
location = %q
insecure = true
`, u.Host))
	for _, insecureFlag := range []bool{false, true} {
		opts := Remote{Insecure: insecureFlag, plainHTTP: plainHTTPNotSpecified}
		opts.ForceTLS()
		repo, err := opts.NewRepository(u.Host+"/app", Common{}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		if repo.Registry.PlainHTTP {
			t.Errorf("--insecure=%v: PlainHTTP = true, want an https:// reference to stay on HTTPS", insecureFlag)
		}
	}
}

func TestDowngradedCredentialGuard_covers(t *testing.T) {
	g := downgradedCredentialGuard{registry: "127.0.0.1:5000"}
	for addr, want := range map[string]bool{
		"127.0.0.1:5000":          true,
		"127.0.0.1:5000/team":     true,
		"127.0.0.1:5000/team/app": true,
		"127.0.0.1:50001":         false,
		"127.0.0.1:500":           false,
		"mirror.example":          false,
		"mirror.example/team/app": false,
	} {
		if got := g.covers(addr); got != want {
			t.Errorf("covers(%q) = %v, want %v", addr, got, want)
		}
	}
}

// The guard sees the key oras-go looks up, not the reference as typed: a
// default port is dropped for the request scheme, and Docker Hub resolves to
// its legacy key. Both must still be refused.
func TestDowngradedCredentialGuard_matchesLookupKeys(t *testing.T) {
	ctx := context.Background()
	refusal := errors.New("refused")
	cred := credentials.Credential{Username: "user", Password: "pass"}
	tests := []struct {
		name       string
		registry   string
		storeKey   string
		resource   properties.Resource
		wantRefuse bool
	}{
		{"default HTTP port", "registry.example:80", "registry.example", properties.Resource{Registry: "registry.example", Path: "repo"}, true},
		{"mixed case", "Registry.Example:5000", "registry.example:5000", properties.Resource{Registry: "registry.example:5000", Path: "repo"}, true},
		{"docker.io", "docker.io", "https://index.docker.io/v1/", properties.Resource{Registry: "docker.io", Path: "library/app"}, true},
		{"registry-1.docker.io", "registry-1.docker.io", "https://index.docker.io/v1/", properties.Resource{Registry: "registry-1.docker.io", Path: "library/app"}, true},
		{"another host", "registry.example:80", "mirror.example", properties.Resource{Registry: "mirror.example", Path: "repo"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := credentials.NewMemoryStore()
			if err := store.Put(ctx, tt.storeKey, cred); err != nil {
				t.Fatal(err)
			}
			guard := newDowngradedCredentialGuard(store, tt.registry, refusal)
			got, err := remote.NewCredentialFunc(guard)(ctx, tt.resource)
			if tt.wantRefuse {
				if !errors.Is(err, refusal) || got != credentials.EmptyCredential {
					t.Fatalf("credential = %+v, error = %v; want the refusal", got, err)
				}
				return
			}
			if err != nil || got != cred {
				t.Fatalf("credential = %+v, error = %v; want the stored credential", got, err)
			}
		})
	}
}
