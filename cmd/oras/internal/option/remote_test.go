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
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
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
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/logutil/logtest"
	"oras.land/oras/internal/testutils"
)

var ts *httptest.Server
var testRepo = "test-repo"
var testTagList = struct {
	Tags []string `json:"tags"`
}{
	Tags: []string{"tag"},
}

// localhostServerCert is a PEM-encoded TLS cert with SAN IPs
// "127.0.0.1" and "[::1]", expiring at Jan 29 16:00:00 2084 GMT.
// adapted from golang crypto/tls:
// go run generate_cert.go  --rsa-bits 4096 --host 127.0.0.1,::1,oras.land --ca --start-date "Jan 1 00:00:00 1970" --duration=1000000h
//
//go:embed testdata/localhostServer.crt
var localhostServerCert []byte

// localhostServerKey is the private key for localhostServerCert.
//
//go:embed testdata/localhostServer.key
var localhostServerKey []byte

// localhostClientCert is a PEM-encoded TLS cert with SAN IPs
// "127.0.0.1" and "[::1]", expiring at Jan 29 16:00:00 2084 GMT.
// adapted from golang crypto/tls (added Client Auth usage):
// go run generate_cert.go  --rsa-bits 4096 --host 127.0.0.1,::1,oras.land --ca --start-date "Jan 1 00:00:00 1970" --duration=1000000h
//
//go:embed testdata/localhostClient.crt
var localhostClientCert []byte

// localhostClientKey is the private key for localhostClientCert.
//
//go:embed testdata/localhostClient.key
var localhostClientKey []byte

func testingKey(s []byte) []byte {
	return bytes.ReplaceAll(s, []byte("TESTING KEY"), []byte("PRIVATE KEY"))
}

func loadTestingTLSConfig() *tls.Config {
	clientCertPool := x509.NewCertPool()
	clientCertPool.AppendCertsFromPEM(localhostClientCert)

	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{loadTestingCert(localhostServerCert, testingKey(localhostServerKey))},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    clientCertPool,
	}

	return tlsConfig
}

func loadTestingCert(certificate, key []byte) tls.Certificate {
	cert, err := tls.X509KeyPair(certificate, key)
	if err != nil {
		panic(fmt.Sprintf("Unable to load testing certificate: %v", err))
	}

	return cert
}

func TestMain(m *testing.M) {
	// Test server
	ts = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		m := r.Method
		switch {
		case p == "/v2/" && m == "GET":
			w.WriteHeader(http.StatusOK)
		case p == fmt.Sprintf("/v2/%s/tags/list", testRepo) && m == "GET":
			if err := json.NewEncoder(w).Encode(testTagList); err != nil {
				http.Error(w, "error encoding", http.StatusBadRequest)
			}
		}
	}))
	ts.TLS = loadTestingTLSConfig()
	ts.StartTLS()
	// Keep the tests away from the containers configuration of the machine.
	restore, err := testutils.IsolateContainersConfig()
	if err != nil {
		fmt.Println("Setup failed:", err)
		os.Exit(1)
	}
	code := m.Run()
	restore()
	ts.Close()
	os.Exit(code)
}

func TestRemote_FlagsInit(_ *testing.T) {
	var test struct {
		Remote
	}

	ApplyFlags(&test, pflag.NewFlagSet("oras-test", pflag.ExitOnError))
}

func writeTestAuthConfig(t *testing.T, auths map[string]credentials.Credential) string {
	t.Helper()
	entries := make(map[string]map[string]string, len(auths))
	for host, cred := range auths {
		encoded := base64.StdEncoding.EncodeToString([]byte(cred.Username + ":" + cred.Password))
		entries[host] = map[string]string{"auth": encoded}
	}
	data, err := json.Marshal(map[string]any{"auths": entries})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return configPath
}

// newTestAuthClient builds the registry client for registry through
// NewRegistry, with plainHTTP as an explicit --plain-http value, and returns
// it as an *auth.Client.
func newTestAuthClient(t *testing.T, opts *Remote, registry string, plainHTTP bool) (*auth.Client, error) {
	t.Helper()
	useEmptyContainersConfig(t)
	opts.plainHTTP = func() (bool, bool) { return plainHTTP, true }
	reg, err := opts.NewRegistry(registry, Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		return nil, err
	}
	client, ok := reg.Client.(*auth.Client)
	if !ok {
		t.Fatalf("Client = %T, want *auth.Client", reg.Client)
	}
	return client, nil
}

func TestRemote_registryClient_RawCredential(t *testing.T) {
	password := make([]byte, 12)
	if _, err := rand.Read(password); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := credentials.Credential{
		Username: "mocked^^??oras-@@!#",
		Password: base64.StdEncoding.EncodeToString(password),
	}
	opts := Remote{
		Username: want.Username,
		Secret:   want.Password,
		Configs:  []string{writeTestAuthConfig(t, nil)},
	}
	client, err := newTestAuthClient(t, &opts, "hostname", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: "hostname"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != want {
		t.Fatalf("expect: %v, got: %v", want, got)
	}

	other, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: "other.example"})
	if err != nil {
		t.Fatalf("unexpected error for other host: %v", err)
	}
	if other != credentials.EmptyCredential {
		t.Fatalf("expected empty credential for other host, got: %v", other)
	}
}

func TestRemote_registryClient_SharedCache(t *testing.T) {
	opts := Remote{
		Username:   "test-user",
		Secret:     "test-password",
		authCaches: newAuthCacheStore(),
	}
	first, err := newTestAuthClient(t, &opts, "hostname", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	const (
		registry = "registry.example.com"
		cacheKey = "repository:test:pull"
		want     = "test-token"
	)
	if _, err := first.Cache.Set(context.Background(), registry, auth.SchemeBearer, cacheKey, func(context.Context) (string, error) {
		return want, nil
	}); err != nil {
		t.Fatalf("unexpected error when populating shared cache: %v", err)
	}

	second, err := newTestAuthClient(t, &opts, "hostname", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if second == first {
		t.Fatal("expected a new auth client")
	}
	got, err := second.Cache.GetToken(context.Background(), registry, auth.SchemeBearer, cacheKey)
	if err != nil {
		t.Fatalf("unexpected error when reading shared cache: %v", err)
	}
	if got != want {
		t.Fatalf("expected cached token %q, got %q", want, got)
	}
}

func TestRemote_registryClient_SharedCacheByCredential(t *testing.T) {
	const (
		registry = "registry.example.com"
		cacheKey = "repository:test:pull"
	)
	store := newAuthCacheStore()
	newClient := func(t *testing.T, opts Remote) *auth.Client {
		t.Helper()
		opts.authCaches = store
		client, err := newTestAuthClient(t, &opts, registry, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return client
	}
	from := newClient(t, Remote{Username: "user-a", Secret: "password-a"})
	if _, err := from.Cache.Set(context.Background(), registry, auth.SchemeBearer, cacheKey, func(context.Context) (string, error) {
		return "token-a", nil
	}); err != nil {
		t.Fatalf("unexpected error when populating cache: %v", err)
	}

	tests := []struct {
		name   string
		opts   Remote
		shared bool
	}{
		{name: "same credential", opts: Remote{Username: "user-a", Secret: "password-a"}, shared: true},
		{name: "different username", opts: Remote{Username: "user-b", Secret: "password-a"}},
		{name: "different password", opts: Remote{Username: "user-a", Secret: "password-b"}},
		{name: "identity token", opts: Remote{Secret: "password-a"}},
		{name: "credential store", opts: Remote{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newClient(t, tt.opts)
			got, err := client.Cache.GetToken(context.Background(), registry, auth.SchemeBearer, cacheKey)
			if tt.shared {
				if err != nil || got != "token-a" {
					t.Fatalf("expected shared cached token, got %q, err %v", got, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected no cached token, got %q", got)
			}
		})
	}
}

func TestRemote_registryClient_StaticCredentialCacheScope(t *testing.T) {
	const (
		host     = "shared.example.com"
		cacheKey = "repository:test:pull"
	)
	tmp := t.TempDir()
	configA := filepath.Join(tmp, "a.json")
	configB := filepath.Join(tmp, "b.json")
	withCredential := func(configs ...string) Remote {
		return Remote{Username: "user", Secret: "password", Configs: configs}
	}

	tests := []struct {
		name         string
		fromRegistry string
		from         Remote
		toRegistry   string
		to           Remote
		shared       bool
	}{
		{
			name:         "same target and configs",
			fromRegistry: "registry.example.com", from: withCredential(configA),
			toRegistry: "registry.example.com", to: withCredential(configA),
			shared: true,
		},
		{
			name:         "different target",
			fromRegistry: "registry.example.com", from: withCredential(configA),
			toRegistry: "other.example.com", to: withCredential(configA),
		},
		{
			name:         "different configs",
			fromRegistry: "registry.example.com", from: withCredential(configA),
			toRegistry: "registry.example.com", to: withCredential(configB),
		},
		{
			name:         "target differing only in case",
			fromRegistry: "Registry.Example.com", from: withCredential(configA),
			toRegistry: "registry.example.com", to: withCredential(configA),
			shared: true,
		},
		{
			name:         "docker.io alias",
			fromRegistry: "docker.io", from: withCredential(configA),
			toRegistry: "registry-1.docker.io", to: withCredential(configA),
			shared: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newAuthCacheStore()
			newClient := func(t *testing.T, registry string, opts Remote) *auth.Client {
				t.Helper()
				opts.authCaches = store
				client, err := newTestAuthClient(t, &opts, registry, false)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return client
			}
			from := newClient(t, tt.fromRegistry, tt.from)
			if _, err := from.Cache.Set(context.Background(), host, auth.SchemeBearer, cacheKey, func(context.Context) (string, error) {
				return "token-from", nil
			}); err != nil {
				t.Fatalf("unexpected error when populating cache: %v", err)
			}

			to := newClient(t, tt.toRegistry, tt.to)
			got, err := to.Cache.GetToken(context.Background(), host, auth.SchemeBearer, cacheKey)
			if tt.shared {
				if err != nil || got != "token-from" {
					t.Fatalf("expected shared cached token, got %q, err %v", got, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected no cached token, got %q", got)
			}
		})
	}
}

func TestRemote_registryClient_SharedCacheByConfig(t *testing.T) {
	tmp := t.TempDir()
	configA := filepath.Join(tmp, "a.json")
	configB := filepath.Join(tmp, "b.json")
	store := newAuthCacheStore()
	newCache := func(t *testing.T, configs ...string) auth.Cache {
		t.Helper()
		opts := Remote{Configs: configs, authCaches: store}
		client, err := newTestAuthClient(t, &opts, "hostname", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return client.Cache
	}
	if newCache(t, configA) != newCache(t, configA) {
		t.Fatal("expected clients using the same registry config to share a cache")
	}
	if newCache(t, configA) == newCache(t, configB) {
		t.Fatal("expected clients using different registry configs not to share a cache")
	}
}

func TestRemote_registryClient_InvocationScopedCache(t *testing.T) {
	const (
		registry = "registry.example.com"
		cacheKey = "repository:test:pull"
	)
	newClient := func(t *testing.T, store *authCacheStore, opts Remote) *auth.Client {
		t.Helper()
		opts.authCaches = store
		client, err := newTestAuthClient(t, &opts, registry, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return client
	}

	// Clients built within the same invocation (same store) with the same
	// credentials share a cache.
	store := newAuthCacheStore()
	from := newClient(t, store, Remote{Username: "user-a", Secret: "password-a"})
	if _, err := from.Cache.Set(context.Background(), registry, auth.SchemeBearer, cacheKey, func(context.Context) (string, error) {
		return "token-a", nil
	}); err != nil {
		t.Fatalf("unexpected error when populating cache: %v", err)
	}
	to := newClient(t, store, Remote{Username: "user-a", Secret: "password-a"})
	got, err := to.Cache.GetToken(context.Background(), registry, auth.SchemeBearer, cacheKey)
	if err != nil || got != "token-a" {
		t.Fatalf("expected shared cache within one invocation, got %q, err %v", got, err)
	}

	// Clients built in a different invocation (different store) do not share
	// the cache, even with identical credentials.
	otherStore := newAuthCacheStore()
	other := newClient(t, otherStore, Remote{Username: "user-a", Secret: "password-a"})
	if _, err := other.Cache.GetToken(context.Background(), registry, auth.SchemeBearer, cacheKey); err == nil {
		t.Fatal("expected cache not to leak across invocations")
	}
}

func TestRemote_registryClient_SharedCacheWiring(t *testing.T) {
	const registry = "registry.example.com"
	newCache := func(t *testing.T, common Common, opts Remote) auth.Cache {
		t.Helper()
		opts.plainHTTP = plainHTTPNotSpecified
		repo, err := opts.NewRepository(registry+"/test", common, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		client, ok := repo.Registry.Client.(*auth.Client)
		if !ok {
			t.Fatalf("unexpected client type %T", repo.Registry.Client)
		}
		return client.Cache
	}

	common := Common{authCaches: newAuthCacheStore()}
	if got, want := newCache(t, common, Remote{Username: "user-a", Secret: "password-a"}), newCache(t, common, Remote{Username: "user-a", Secret: "password-a"}); got != want {
		t.Fatal("expected clients with the same credentials in one invocation to share a cache")
	}
	if newCache(t, common, Remote{Username: "user-a", Secret: "password-a"}) == newCache(t, common, Remote{Username: "user-b", Secret: "password-b"}) {
		t.Fatal("expected clients with different credentials not to share a cache")
	}
}

func TestRemote_ensureAuthCaches_Reexecution(t *testing.T) {
	cmd := &cobra.Command{}
	common := Common{}
	remote := Remote{}
	if err := common.Parse(cmd); err != nil {
		t.Fatal(err)
	}
	remote.ensureAuthCaches(common)
	first := remote.authCaches
	if first == nil {
		t.Fatal("expected initial auth cache store")
	}
	if err := common.Parse(cmd); err != nil {
		t.Fatal(err)
	}
	remote.ensureAuthCaches(common)
	if remote.authCaches == first || remote.authCaches != common.authCaches {
		t.Fatal("expected remote to bind to the new invocation's store")
	}
	remote.ensureAuthCaches(Common{})
	if remote.authCaches != common.authCaches {
		t.Fatal("missing common store must not reset the remote cache")
	}
}

func TestRemote_registryClient_skipTlsVerify(t *testing.T) {
	opts := Remote{
		Insecure: true,
	}
	client, err := newTestAuthClient(t, &opts, "hostname", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()
}

func TestRemote_registryClient_CARoots(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	opts := Remote{
		CACertFilePath: caPath,
	}
	client, err := newTestAuthClient(t, &opts, "hostname", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()
}

func TestRemote_registryClient_resolve(t *testing.T) {
	URL, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("invalid url in test server: %s", ts.URL)
	}

	testHost := "test.unit.oras"
	opts := Remote{
		resolveFlag: []string{fmt.Sprintf("%s:%s:%s", testHost, URL.Port(), URL.Hostname())},
		Insecure:    true,
	}
	client, err := newTestAuthClient(t, &opts, testHost, false)
	if err != nil {
		t.Fatalf("unexpected error when creating auth client: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("https://%s:%s", testHost, URL.Port()), nil)
	if err != nil {
		t.Fatalf("unexpected error when generating request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error when sending request: %v", err)
	}
	resp.Body.Close()
}

func plainHTTPEnabled() (plainHTTP bool, fromFlag bool) {
	return true, true
}
func HTTPSEnabled() (plainHTTP bool, fromFlag bool) {
	return false, true
}
func plainHTTPNotSpecified() (plainHTTP bool, fromFlag bool) {
	return false, false
}

func TestRemote_NewRegistry(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	opts := struct {
		Remote
		Common
	}{
		Remote{
			CACertFilePath: caPath,
			plainHTTP:      plainHTTPNotSpecified,
		},
		Common{},
	}
	uri, err := url.ParseRequestURI(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	reg, err := opts.NewRegistry(uri.Host, opts.Common, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err = reg.Ping(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemote_NewRepository(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	opts := struct {
		Remote
		Common
	}{
		Remote{
			CACertFilePath: caPath,
			plainHTTP:      plainHTTPNotSpecified,
		},
		Common{},
	}

	uri, err := url.ParseRequestURI(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	repo, err := opts.NewRepository(uri.Host+"/"+testRepo, opts.Common, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err = repo.Tags(context.Background(), "", func(got []string) error {
		want := []string{"tag"}
		if len(got) != len(testTagList.Tags) || !reflect.DeepEqual(got, want) {
			return fmt.Errorf("expect: %v, got: %v", testTagList.Tags, got)
		}
		return nil
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemote_NewRepositoryMTLS(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	clientCertPath := filepath.Join(t.TempDir(), "oras-test-client.pem")
	if err := os.WriteFile(clientCertPath, localhostClientCert, 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	clientKeyPath := filepath.Join(t.TempDir(), "oras-test-client.key")
	if err := os.WriteFile(clientKeyPath, testingKey(localhostClientKey), 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	opts := struct {
		Remote
		Common
	}{
		Remote{
			CACertFilePath: caPath,
			CertFilePath:   clientCertPath,
			KeyFilePath:    clientKeyPath,
			plainHTTP:      plainHTTPNotSpecified,
		},
		Common{},
	}

	uri, err := url.ParseRequestURI(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	repo, err := opts.NewRepository(uri.Host+"/"+testRepo, opts.Common, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err = repo.Tags(context.Background(), "", func(got []string) error {
		want := []string{"tag"}
		if len(got) != len(testTagList.Tags) || !reflect.DeepEqual(got, want) {
			return fmt.Errorf("expect: %v, got: %v", testTagList.Tags, got)
		}
		return nil
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemote_NewRepository_Retry(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0644); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	retries, count := 3, 0
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count++
		if count < retries {
			http.Error(w, "error", http.StatusTooManyRequests)
			return
		}
		err := json.NewEncoder(w).Encode(testTagList)
		if err != nil {
			http.Error(w, "error encoding", http.StatusBadRequest)
		}
	}))
	ts.TLS = loadTestingTLSConfig()
	ts.StartTLS()
	defer ts.Close()
	opts := struct {
		Remote
		Common
	}{
		Remote{
			CACertFilePath: caPath,
			plainHTTP:      plainHTTPNotSpecified,
		},
		Common{},
	}

	uri, err := url.ParseRequestURI(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	repo, err := opts.NewRepository(uri.Host+"/"+testRepo, opts.Common, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if err = repo.Tags(context.Background(), "", func(got []string) error {
		want := []string{"tag"}
		if len(got) != len(testTagList.Tags) || !reflect.DeepEqual(got, want) {
			return fmt.Errorf("expect: %v, got: %v", testTagList.Tags, got)
		}
		return nil
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if count != retries {
		t.Errorf("expected %d retries, got %d", retries, count)
	}
}

func TestRemote_default_localhost(t *testing.T) {
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	got := opts.isPlainHTTP("localhost")
	if got != true {
		t.Fatalf("tls should be disabled when domain is localhost")
	}

	got = opts.isPlainHTTP("localhost:9090")
	if got != true {
		t.Fatalf("tls should be disabled when domain is localhost")
	}

	for _, reg := range []string{"LOCALHOST", "Localhost:9090"} {
		if !opts.isPlainHTTP(reg) {
			t.Fatalf("isPlainHTTP(%q) = false, want true", reg)
		}
	}

	var zero Remote
	if !zero.isPlainHTTP("localhost:5000") {
		t.Fatal("zero-value Remote.isPlainHTTP(localhost:5000) = false, want true")
	}
	if zero.isPlainHTTP("registry.example.com") {
		t.Fatal("zero-value Remote.isPlainHTTP(registry.example.com) = true, want false")
	}
}

func TestRemote_isPlainHTTP_localhost(t *testing.T) {
	opts := Remote{plainHTTP: plainHTTPEnabled}
	isplainHTTP := opts.isPlainHTTP("localhost")
	if isplainHTTP != true {
		t.Fatalf("tls should be disabled when domain is localhost and --plain-http is used")
	}

	isplainHTTP = opts.isPlainHTTP("localhost:9090")
	if isplainHTTP != true {
		t.Fatalf("tls should be disabled when domain is localhost and --plain-http is used")
	}
}

func TestRemote_isPlainHTTP_explicitHTTPS(t *testing.T) {
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	opts.ForceTLS()
	for _, registry := range []string{"localhost", "localhost:9090", "registry.example"} {
		if opts.isPlainHTTP(registry) {
			t.Errorf("isPlainHTTP(%q) = true, want TLS for an explicit https:// scheme", registry)
		}
	}

	// --insecure does not select plain HTTP. The TLS decision stays false.
	opts.Insecure = true
	if opts.isPlainHTTP("localhost") {
		t.Fatal("isPlainHTTP(localhost) = true with --insecure, want TLS")
	}
}

func TestRemote_isHTTPS_localhost(t *testing.T) {
	opts := Remote{plainHTTP: HTTPSEnabled}
	got := opts.isPlainHTTP("localhost")
	if got != false {
		t.Fatalf("tls should be enabled when domain is localhost and --plain-http=false is used")
	}

	got = opts.isPlainHTTP("localhost:9090")
	if got != false {
		t.Fatalf("tls should be enabled when domain is localhost and --plain-http=false is used")
	}
}

func TestRemote_parseResolve_err(t *testing.T) {
	tests := []struct {
		name string
		opts *Remote
	}{
		{
			name: "invalid flag",
			opts: &Remote{resolveFlag: []string{"this-shouldn't_work"}},
		},
		{
			name: "no host",
			opts: &Remote{resolveFlag: []string{":port:address"}},
		},
		{
			name: "no host with valid port and IP",
			opts: &Remote{resolveFlag: []string{":443:127.0.0.1"}},
		},
		{
			name: "no address",
			opts: &Remote{resolveFlag: []string{"host:port:"}},
		},
		{
			name: "invalid address",
			opts: &Remote{resolveFlag: []string{"host:port:invalid-ip"}},
		},
		{
			name: "no port",
			opts: &Remote{resolveFlag: []string{"host::address"}},
		},
		{
			name: "invalid source port",
			opts: &Remote{resolveFlag: []string{"host:port:address"}},
		},
		{
			name: "invalid destination port",
			opts: &Remote{resolveFlag: []string{"host:443:address:port"}},
		},
		{
			name: "no source port",
			opts: &Remote{resolveFlag: []string{"host::address"}},
		},
		{
			name: "IPv6 address without brackets",
			opts: &Remote{resolveFlag: []string{"host:443:::1"}},
		},
		{
			name: "IPv6 address without closing bracket",
			opts: &Remote{resolveFlag: []string{"host:443:[::1"}},
		},
		{
			name: "IPv6 address with trailing characters",
			opts: &Remote{resolveFlag: []string{"host:443:[::1]5000"}},
		},
		{
			name: "IPv6 address with invalid destination port",
			opts: &Remote{resolveFlag: []string{"host:443:[::1]:port"}},
		},
		{
			name: "zero source port",
			opts: &Remote{resolveFlag: []string{"host:0:192.168.1.1"}},
		},
		{
			name: "negative source port",
			opts: &Remote{resolveFlag: []string{"host:-443:192.168.1.1"}},
		},
		{
			name: "signed source port",
			opts: &Remote{resolveFlag: []string{"host:+443:192.168.1.1"}},
		},
		{
			name: "source port out of range",
			opts: &Remote{resolveFlag: []string{"host:65536:192.168.1.1"}},
		},
		{
			name: "source port with spaces",
			opts: &Remote{resolveFlag: []string{"host: 443:192.168.1.1"}},
		},
		{
			name: "zero destination port",
			opts: &Remote{resolveFlag: []string{"host:443:192.168.1.1:0"}},
		},
		{
			name: "negative destination port",
			opts: &Remote{resolveFlag: []string{"host:443:192.168.1.1:-5000"}},
		},
		{
			name: "destination port out of range",
			opts: &Remote{resolveFlag: []string{"host:443:192.168.1.1:70000"}},
		},
		{
			name: "empty destination port",
			opts: &Remote{resolveFlag: []string{"host:443:192.168.1.1:"}},
		},
		{
			name: "IPv6 address with destination port out of range",
			opts: &Remote{resolveFlag: []string{"host:443:[::1]:70000"}},
		},
		{
			name: "IPv6 host without closing bracket",
			opts: &Remote{resolveFlag: []string{"[::1:5000:127.0.0.1"}},
		},
		{
			name: "IPv6 host without port separator after bracket",
			opts: &Remote{resolveFlag: []string{"[::1]5000:127.0.0.1"}},
		},
		{
			name: "empty bracketed host",
			opts: &Remote{resolveFlag: []string{"[]:5000:127.0.0.1"}},
		},
		{
			name: "bracketed IPv4 host",
			opts: &Remote{resolveFlag: []string{"[127.0.0.1]:5000:127.0.0.1"}},
		},
		{
			name: "bracketed hostname",
			opts: &Remote{resolveFlag: []string{"[example.com]:5000:127.0.0.1"}},
		},
		{
			name: "IPv6 host missing address",
			opts: &Remote{resolveFlag: []string{"[::1]:5000"}},
		},
		{
			name: "IPv6 host with zone",
			opts: &Remote{resolveFlag: []string{"[fe80::1%eth0]:5000:127.0.0.1"}},
		},
		{
			name: "IPv6 address with zone",
			opts: &Remote{resolveFlag: []string{"host:443:[fe80::1%eth0]:5000"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.opts.parseResolve(nil); err == nil {
				t.Errorf("Expecting error in Remote.parseResolve()")
			}
		})
	}
}

func TestRemote_parseResolve(t *testing.T) {
	tests := []struct {
		name string
		opts *Remote
	}{
		{
			name: "fromHost:fromPort:toIp",
			opts: &Remote{resolveFlag: []string{"host:443:0.0.0.0"}},
		},
		{
			name: "fromHost:fromPort:toIp:toPort",
			opts: &Remote{resolveFlag: []string{"host:443:0.0.0.0:5000"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.opts.parseResolve(nil); err != nil {
				t.Errorf("Remote.parseResolve() error = %v", err)
			}
		})
	}
}

func TestRemote_parseResolve_dialAddress(t *testing.T) {
	tests := []struct {
		name    string
		resolve string
		addr    string
		want    string
	}{
		{"IPv4 address", "host:443:192.168.1.1", "host:443", "192.168.1.1:443"},
		{"IPv4 address and port", "host:443:192.168.1.1:5000", "host:443", "192.168.1.1:5000"},
		{"IPv6 address", "host:443:[::1]", "host:443", "[::1]:443"},
		{"IPv6 address and port", "host:443:[fe80::1]:5000", "host:443", "[fe80::1]:5000"},
		{"unmatched address", "host:443:[::1]:5000", "other:443", "other:443"},
		{"unmatched port", "host:443:192.168.1.1", "host:5000", "host:5000"},
		{"highest ports", "host:65535:192.168.1.1:65535", "host:65535", "192.168.1.1:65535"},
		{"upper-case host", "REG.example.com:443:192.168.1.1", "reg.example.com:443", "192.168.1.1:443"},
		{"upper-case dialed host", "reg.example.com:443:192.168.1.1", "Reg.Example.COM:443", "192.168.1.1:443"},
		{"lowest ports", "host:1:192.168.1.1:1", "host:1", "192.168.1.1:1"},
		{"IPv6 host to IPv4 address", "[::1]:5000:127.0.0.1", "[::1]:5000", "127.0.0.1:5000"},
		{"IPv6 host to IPv4 address and port", "[::1]:5000:127.0.0.1:8080", "[::1]:5000", "127.0.0.1:8080"},
		{"IPv6 host to IPv6 address and port", "[2001:DB8::1]:443:[::1]:5000", "[2001:db8::1]:443", "[::1]:5000"},
		{"IPv4-mapped IPv6 host", "[::ffff:127.0.0.1]:5000:127.0.0.1:8080", "[::ffff:127.0.0.1]:5000", "127.0.0.1:8080"},
		{"IPv4-mapped IPv6 host hex form", "[::ffff:127.0.0.1]:5000:127.0.0.1:8080", "[::ffff:7f00:1]:5000", "127.0.0.1:8080"},
		{"non-canonical IPv6 host", "[2001:db8:0:0::1]:443:127.0.0.1", "[2001:db8::1]:443", "127.0.0.1:443"},
		{"expanded loopback IPv6 host", "[0:0:0:0:0:0:0:1]:5000:127.0.0.1", "[::1]:5000", "127.0.0.1:5000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			errDialed := errors.New("dialed")
			baseDial := func(_ context.Context, _, addr string) (net.Conn, error) {
				got = addr
				return nil, errDialed
			}
			opts := &Remote{resolveFlag: []string{tt.resolve}}
			dial, err := opts.parseResolve(baseDial)
			if err != nil {
				t.Fatalf("Remote.parseResolve() error = %v", err)
			}
			if _, err := dial(t.Context(), "tcp", tt.addr); !errors.Is(err, errDialed) {
				t.Fatalf("dial error = %v, want %v", err, errDialed)
			}
			if got != tt.want {
				t.Errorf("dialed address = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRemote_parseCustomHeaders(t *testing.T) {
	tests := []struct {
		name        string
		headerFlags []string
		want        http.Header
		wantErr     bool
	}{
		{
			name:        "no custom header is provided",
			headerFlags: []string{},
			want:        nil,
			wantErr:     false,
		},
		{
			name:        "one name-value pair",
			headerFlags: []string{"key:value"},
			want:        http.Header{"Key": {"value"}},
			wantErr:     false,
		},
		{
			name:        "multiple name-value pairs",
			headerFlags: []string{"key:value", "k:v"},
			want:        http.Header{"Key": {"value"}, "K": {"v"}},
			wantErr:     false,
		},
		{
			name:        "multiple name-value pairs with commas",
			headerFlags: []string{"key:value,value2,value3", "k:v,v2,v3"},
			want:        http.Header{"Key": {"value,value2,value3"}, "K": {"v,v2,v3"}},
			wantErr:     false,
		},
		{
			name:        "empty string is a valid value",
			headerFlags: []string{"k:", "key:value,value2,value3"},
			want:        http.Header{"K": {""}, "Key": {"value,value2,value3"}},
			wantErr:     false,
		},
		{
			name:        "multiple colons are allowed",
			headerFlags: []string{"k::::v,v2,v3", "key:value,value2,value3"},
			want:        http.Header{"K": {":::v,v2,v3"}, "Key": {"value,value2,value3"}},
			wantErr:     false,
		},
		{
			name:        "name with spaces",
			headerFlags: []string{"bar   :b"},
			want:        http.Header{"bar   ": {"b"}},
			wantErr:     false,
		},
		{
			name:        "value with spaces",
			headerFlags: []string{"foo:   a"},
			want:        http.Header{"Foo": {"   a"}},
			wantErr:     false,
		},
		{
			name:        "repeated pairs",
			headerFlags: []string{"key:value", "key:value"},
			want:        http.Header{"Key": {"value", "value"}},
			wantErr:     false,
		},
		{
			name:        "repeated name with different values",
			headerFlags: []string{"key:value", "key:value2"},
			want:        http.Header{"Key": {"value", "value2"}},
			wantErr:     false,
		},
		{
			name:        "names differing only in case share one header, in flag order",
			headerFlags: []string{"X-Api-Key:value1", "x-api-key:value2", "X-API-KEY:value3"},
			want:        http.Header{"X-Api-Key": {"value1", "value2", "value3"}},
			wantErr:     false,
		},
		{
			name:        "lowercase user-agent uses the canonical name",
			headerFlags: []string{"user-agent:custom"},
			want:        http.Header{"User-Agent": {"custom"}},
			wantErr:     false,
		},
		{
			name:        "one valid header and one invalid header(no pair)",
			headerFlags: []string{"key:value,value2,value3", "vk"},
			want:        nil,
			wantErr:     true,
		},
		{
			name:        "one valid header and one invalid header(empty name)",
			headerFlags: []string{":v", "key:value,value2,value3"},
			want:        nil,
			wantErr:     true,
		},
		{
			name:        "pure-space name is invalid",
			headerFlags: []string{" :  foo "},
			want:        nil,
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &Remote{
				headerFlags: tt.headerFlags,
			}
			if err := opts.parseCustomHeaders(); (err != nil) != tt.wantErr {
				t.Errorf("Remote.parseCustomHeaders() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(tt.want, opts.headers) {
				t.Errorf("Remote.parseCustomHeaders() = %v, want %v", opts.headers, tt.want)
			}
		})
	}
}

func TestRemote_registryClient_StaticCredentialDefaultPort(t *testing.T) {
	const (
		cliUser = "cli-user"
		cliPass = "cli-pass"
	)
	configPath := writeTestAuthConfig(t, map[string]credentials.Credential{})
	wantCred := credentials.Credential{Username: cliUser, Password: cliPass}

	tests := []struct {
		name             string
		registry         string
		resourceRegistry string
		plainHTTP        bool
		want             bool
	}{
		// auth.Client passes the request host with the default port of its
		// scheme stripped, lower-cased, and with registry-1.docker.io mapped
		// to docker.io.
		{"HTTPS default port", "example.com:443", "example.com", false, true},
		{"HTTPS default port on neither side", "example.com", "example.com", false, true},
		{"HTTP default port", "reg:80", "reg", true, true},
		{"non-default port stays in the store", "example.com", "example.com:5000", false, false},
		{"HTTPS default port under HTTP stays in the store", "reg", "reg:443", true, false},
		{"Docker Hub alias", "docker.io", "docker.io", false, true},
		{"Docker Hub endpoint", "registry-1.docker.io", "docker.io", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Remote{
				Username: cliUser,
				Secret:   cliPass,
				Configs:  []string{configPath},
			}
			client, err := newTestAuthClient(t, &opts, tt.registry, tt.plainHTTP)
			if err != nil {
				t.Fatalf("newTestAuthClient() error = %v", err)
			}
			got, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: tt.resourceRegistry})
			if err != nil {
				t.Fatalf("CredentialFunc() error = %v", err)
			}
			if tt.want {
				if got != wantCred {
					t.Fatalf("CredentialFunc() = %+v, want %+v", got, wantCred)
				}
				return
			}
			if got != credentials.EmptyCredential {
				t.Fatalf("CredentialFunc() = %+v, want empty credential", got)
			}
		})
	}
}

func TestRemoteNewRegistryScopesClientCertificateToEffectiveHost(t *testing.T) {
	tempDir := t.TempDir()
	clientCertPath := filepath.Join(tempDir, "oras-test-client.pem")
	if err := os.WriteFile(clientCertPath, localhostClientCert, 0600); err != nil {
		t.Fatal(err)
	}
	clientKeyPath := filepath.Join(tempDir, "oras-test-client.key")
	if err := os.WriteFile(clientKeyPath, testingKey(localhostClientKey), 0600); err != nil {
		t.Fatal(err)
	}
	// docker.io is served by registry-1.docker.io, which --resolve points at
	// a local registry that records whether it received the certificate.
	certificate := make(chan bool, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case certificate <- len(r.TLS.PeerCertificates) > 0:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	server.TLS = loadTestingTLSConfig()
	server.StartTLS()
	defer server.Close()
	addr := server.Listener.Addr().(*net.TCPAddr)

	useEmptyContainersConfig(t)
	opts := Remote{
		CertFilePath: clientCertPath,
		KeyFilePath:  clientKeyPath,
		Insecure:     true, // the test certificate is not for registry-1.docker.io
		plainHTTP:    plainHTTPNotSpecified,
		resolveFlag:  []string{fmt.Sprintf("registry-1.docker.io:443:%s:%d", addr.IP, addr.Port)},
	}
	reg, err := opts.NewRegistry("docker.io", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !<-certificate {
		t.Fatal("client certificate was not sent to registry-1.docker.io, the host of docker.io")
	}
}

// withDefaultTransport replaces http.DefaultTransport, which every registry
// client clones as its base transport, with a clone changed by configure until
// the test ends.
func withDefaultTransport(t *testing.T, configure func(*http.Transport)) {
	t.Helper()
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	configure(transport)
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
	})
}

func TestRemote_registryClientScopesClientCertificateToRegistry(t *testing.T) {
	sinkCertificate := make(chan bool, 1)
	sink := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkCertificate <- len(r.TLS.PeerCertificates) > 0
		w.WriteHeader(http.StatusNoContent)
	}))
	sink.TLS = loadTestingTLSConfig()
	sink.StartTLS()
	defer sink.Close()

	sourceCertificate := make(chan bool, 1)
	source := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceCertificate <- len(r.TLS.PeerCertificates) > 0
		http.Redirect(w, r, sink.URL, http.StatusFound)
	}))
	source.TLS = loadTestingTLSConfig()
	source.StartTLS()
	defer source.Close()

	tempDir := t.TempDir()
	caPath := filepath.Join(tempDir, "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0600); err != nil {
		t.Fatal(err)
	}
	clientCertPath := filepath.Join(tempDir, "oras-test-client.pem")
	if err := os.WriteFile(clientCertPath, localhostClientCert, 0600); err != nil {
		t.Fatal(err)
	}
	clientKeyPath := filepath.Join(tempDir, "oras-test-client.key")
	if err := os.WriteFile(clientKeyPath, testingKey(localhostClientKey), 0600); err != nil {
		t.Fatal(err)
	}

	sourceURL, err := url.Parse(source.URL)
	if err != nil {
		t.Fatal(err)
	}
	opts := Remote{
		CACertFilePath: caPath,
		CertFilePath:   clientCertPath,
		KeyFilePath:    clientKeyPath,
	}
	client, err := newTestAuthClient(t, &opts, sourceURL.Host, false)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, source.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if !<-sourceCertificate {
		t.Fatal("client certificate was not sent to the configured registry")
	}
	if <-sinkCertificate {
		t.Fatal("client certificate was sent to a different redirect origin")
	}
}

func TestRemote_registryClientDoesNotSendClientCertificateToHTTPSProxy(t *testing.T) {
	proxyCertificate := make(chan bool, 2)
	var registryAddress string
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCertificate <- len(r.TLS.PeerCertificates) > 0
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Host != registryAddress {
			http.Error(w, "unexpected CONNECT target", http.StatusForbidden)
			return
		}
		upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", registryAddress)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "proxy does not support hijacking", http.StatusInternalServerError)
			return
		}
		downstream, rw, err := hijacker.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			_ = downstream.Close()
			_ = upstream.Close()
			return
		}
		if err := rw.Flush(); err != nil {
			_ = downstream.Close()
			_ = upstream.Close()
			return
		}
		go func() {
			defer downstream.Close()
			defer upstream.Close()
			_, _ = io.Copy(downstream, upstream)
		}()
		go func() {
			defer downstream.Close()
			defer upstream.Close()
			_, _ = io.Copy(upstream, downstream)
		}()
	}))
	proxy.TLS = loadTestingTLSConfig()
	proxy.TLS.ClientAuth = tls.RequestClientCert
	proxy.StartTLS()
	defer proxy.Close()

	registryCertificate := make(chan bool, 1)
	registry := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryCertificate <- len(r.TLS.PeerCertificates) > 0
		w.WriteHeader(http.StatusNoContent)
	}))
	registry.TLS = loadTestingTLSConfig()
	registry.TLS.ClientAuth = tls.RequestClientCert
	registry.StartTLS()
	defer registry.Close()
	registryURL, err := url.Parse(registry.URL)
	if err != nil {
		t.Fatal(err)
	}
	registryAddress = registryURL.Host

	tempDir := t.TempDir()
	caPath := filepath.Join(tempDir, "oras-test.pem")
	if err := os.WriteFile(caPath, localhostServerCert, 0600); err != nil {
		t.Fatal(err)
	}
	clientCertPath := filepath.Join(tempDir, "oras-test-client.pem")
	if err := os.WriteFile(clientCertPath, localhostClientCert, 0600); err != nil {
		t.Fatal(err)
	}
	clientKeyPath := filepath.Join(tempDir, "oras-test-client.key")
	if err := os.WriteFile(clientKeyPath, testingKey(localhostClientKey), 0600); err != nil {
		t.Fatal(err)
	}
	opts := Remote{
		CACertFilePath: caPath,
		CertFilePath:   clientCertPath,
		KeyFilePath:    clientKeyPath,
	}
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		registry   string
		plainHTTP  bool
		requestURL string
	}{
		{"HTTPS registry", registryURL.Host, false, registry.URL},
		{"plain HTTP registry", "registry.example", true, "http://registry.example/v2/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// HTTPS_PROXY cannot be used: Go never proxies loopback addresses.
			withDefaultTransport(t, func(transport *http.Transport) {
				transport.Proxy = http.ProxyURL(proxyURL)
			})
			client, err := newTestAuthClient(t, &opts, tt.registry, tt.plainHTTP)
			if err != nil {
				t.Fatal(err)
			}

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tt.requestURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if presented := <-proxyCertificate; presented {
				t.Fatal("registry client certificate was sent to the HTTPS proxy")
			}
			if !tt.plainHTTP && !<-registryCertificate {
				t.Fatal("registry did not receive its client certificate through the HTTPS proxy")
			}
		})
	}
}

func TestRemote_registryClientPreservesTLSHandshakeTimeout(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// The listener never answers the ClientHello. It reports how long the
	// client kept the first connection open before giving up the handshake.
	abandoned := make(chan time.Duration, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		start := time.Now()
		_, _ = io.Copy(io.Discard, conn)
		abandoned <- time.Since(start)
	}()

	tempDir := t.TempDir()
	clientCertPath := filepath.Join(tempDir, "oras-test-client.pem")
	if err := os.WriteFile(clientCertPath, localhostClientCert, 0600); err != nil {
		t.Fatal(err)
	}
	clientKeyPath := filepath.Join(tempDir, "oras-test-client.key")
	if err := os.WriteFile(clientKeyPath, testingKey(localhostClientKey), 0600); err != nil {
		t.Fatal(err)
	}
	opts := Remote{
		CertFilePath: clientCertPath,
		KeyFilePath:  clientKeyPath,
	}
	withDefaultTransport(t, func(transport *http.Transport) {
		transport.TLSHandshakeTimeout = 20 * time.Millisecond
	})
	client, err := newTestAuthClient(t, &opts, listener.Addr().String(), false)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+listener.Addr().String()+"/v2/", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Error("expected TLS handshake timeout")
		}
	}()
	select {
	case elapsed := <-abandoned:
		if elapsed > time.Second {
			t.Fatalf("TLS handshake timeout took %v", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not give up the TLS handshake")
	}
	// Stop the retries.
	cancel()
	<-done
}

func TestRemote_registryClientScopesCustomHeadersToRegistry(t *testing.T) {
	const secret = "private-api-key"

	sinkHeader := make(chan string, 1)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkHeader <- r.Header.Get("X-API-Key")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer sink.Close()

	sourceHeader := make(chan string, 1)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceHeader <- r.Header.Get("X-API-Key")
		http.Redirect(w, r, sink.URL, http.StatusFound)
	}))
	defer source.Close()

	sourceURL, err := url.Parse(source.URL)
	if err != nil {
		t.Fatal(err)
	}
	opts := Remote{headerFlags: []string{"X-API-Key: " + secret}}
	if err := opts.parseCustomHeaders(); err != nil {
		t.Fatal(err)
	}
	client, err := newTestAuthClient(t, &opts, sourceURL.Host, true)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, source.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if got := <-sourceHeader; got != secret {
		t.Fatalf("configured registry received X-API-Key %q, want %q", got, secret)
	}
	if got := <-sinkHeader; got != "" {
		t.Fatalf("different redirect origin received X-API-Key %q", got)
	}
}

func TestRemote_registryClientKeepsMixedCaseHeaderOrder(t *testing.T) {
	received := make(chan []string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var values []string
		for _, v := range r.Header.Values("X-Api-Key") {
			for _, part := range strings.Split(v, ",") {
				values = append(values, strings.TrimSpace(part))
			}
		}
		received <- values
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"value1", "value2"}
	// The values used to be merged in map iteration order, so a single
	// request could pass by chance. Build the client repeatedly.
	for i := 0; i < 50; i++ {
		opts := Remote{headerFlags: []string{"X-Api-Key: value1", "x-api-key: value2"}}
		if err := opts.parseCustomHeaders(); err != nil {
			t.Fatal(err)
		}
		client, err := newTestAuthClient(t, &opts, serverURL.Host, true)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if got := <-received; !reflect.DeepEqual(got, want) {
			t.Fatalf("attempt %d: registry received X-Api-Key %q, want %q", i+1, got, want)
		}
	}
}

func TestRemote_registryClientDoesNotShareHeaderState(t *testing.T) {
	received := make(chan http.Header, 1)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer sink.Close()

	opts := Remote{headerFlags: []string{"X-API-Key: private-api-key"}}
	if err := opts.parseCustomHeaders(); err != nil {
		t.Fatal(err)
	}
	if _, err := newTestAuthClient(t, &opts, "registry.example", true); err != nil {
		t.Fatal(err)
	}
	client, err := newTestAuthClient(t, &opts, "registry.example", true)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, sink.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	header := <-received
	if got := header.Get("X-API-Key"); got != "" {
		t.Fatalf("different origin received X-API-Key %q", got)
	}
	if got := header.Get("User-Agent"); !strings.HasPrefix(got, "oras/") {
		t.Fatalf("different origin received User-Agent %q, want oras/ prefix", got)
	}
}

func TestRemote_NewRepository_referrersAPI(t *testing.T) {
	tests := []struct {
		name  string
		state referrersState
		want  properties.ReferrersAPI
	}{
		{"unknown", ReferrersStateUnknown, properties.ReferrersAPIUnknown},
		{"supported", ReferrersStateSupported, properties.ReferrersAPISupported},
		{"unsupported", ReferrersStateUnsupported, properties.ReferrersAPIUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Remote{
				DistributionSpec: DistributionSpec{ReferrersAPI: tt.state},
				plainHTTP:        plainHTTPNotSpecified,
			}
			repo, err := opts.NewRepository("localhost:5000/test", Common{}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatalf("Remote.NewRepository() error = %v", err)
			}
			if got := repo.ReferrersCapability(); got != tt.want {
				t.Errorf("Repository.ReferrersCapability() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRemote_registryClient_dockerHubCredential(t *testing.T) {
	// docker.io credentials are saved under the legacy index key, but requests
	// go to registry-1.docker.io.
	configPath := filepath.Join(t.TempDir(), "config.json")
	encoded := base64.StdEncoding.EncodeToString([]byte("mocked-user:mocked-pass"))
	config := fmt.Sprintf(`{"auths":{"https://index.docker.io/v1/":{"auth":%q}}}`, encoded)
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	opts := Remote{Configs: []string{configPath}}
	client, err := newTestAuthClient(t, &opts, "registry-1.docker.io", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := client.CredentialFunc(context.Background(), properties.Resource{Registry: "registry-1.docker.io"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Username != "mocked-user" || got.Password != "mocked-pass" {
		t.Fatalf("expect credential from index.docker.io key, got: %v", got)
	}
}

func TestRemote_NewRegistry_scheme(t *testing.T) {
	opts := Remote{}
	if _, err := opts.NewRegistry("http://localhost:5000", Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("expect NewRegistry to reject a URL scheme")
	}
	if _, err := opts.NewRepository("http://localhost:5000/repo", Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("expect NewRepository to reject a URL scheme")
	}
}

func TestRemote_warningHandler(t *testing.T) {
	logger, hook := logtest.NewLogger(slog.LevelInfo)
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	newWarning := func(text string) remote.Warning {
		return remote.Warning{WarningValue: remote.WarningValue{Code: 299, Agent: "-", Text: text}}
	}

	// handlers for the same registry share dedup state across clients
	repo, err := opts.NewRepository("localhost:5000/repo", Common{}, logger)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	reg, err := opts.NewRegistry("localhost:5000", Common{}, logger)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	repo.Registry.HandleWarning(newWarning("foo"))
	repo.Registry.HandleWarning(newWarning("foo"))
	reg.HandleWarning(newWarning("foo"))
	reg.HandleWarning(newWarning("bar"))

	// a different registry logs separately
	other, err := opts.NewRegistry("localhost:6000", Common{}, logger)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	other.HandleWarning(newWarning("foo"))
	other.HandleWarning(newWarning("foo"))

	want := []struct {
		registry string
		text     string
	}{
		{"localhost:5000", "foo"},
		{"localhost:5000", "bar"},
		{"localhost:6000", "foo"},
	}
	entries := hook.AllEntries()
	if len(entries) != len(want) {
		t.Fatalf("got %d log entries, want %d: %v", len(entries), len(want), entries)
	}
	for i, w := range want {
		if entries[i].Level != slog.LevelWarn {
			t.Errorf("entry %d level = %v, want %v", i, entries[i].Level, slog.LevelWarn)
		}
		if entries[i].Message != w.text {
			t.Errorf("entry %d message = %q, want %q", i, entries[i].Message, w.text)
		}
		if got := entries[i].Data["registry"]; got != w.registry {
			t.Errorf("entry %d registry = %v, want %v", i, got, w.registry)
		}
	}
}

func TestRemote_ConfigPath_independentOfClient(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}

	opts := Remote{Configs: []string{configPath}}
	got, err := opts.ConfigPath()
	if err != nil {
		t.Fatalf("ConfigPath() error = %v", err)
	}
	if got != configPath {
		t.Errorf("ConfigPath() = %q, want %q", got, configPath)
	}

	decorated := opts.DecorateCredentialError(auth.ErrBasicCredentialNotFound)
	wantQuotedPath := fmt.Sprintf("at %q", configPath)
	if !strings.Contains(decorated.Recommendation, wantQuotedPath) {
		t.Errorf("DecorateCredentialError() recommendation = %q, want substring %q", decorated.Recommendation, wantQuotedPath)
	}

	secondConfig := filepath.Join(dir, "config2.json")
	if err := os.WriteFile(secondConfig, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}
	multiOpts := Remote{Configs: []string{configPath, secondConfig}}
	if _, err := multiOpts.ConfigPath(); err == nil {
		t.Error("ConfigPath() with multiple config files = nil, want error")
	}

	invalidConfig := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalidConfig, []byte(`{invalid`), 0o600); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}
	invalidOpts := Remote{Configs: []string{invalidConfig}}
	if _, err := invalidOpts.ConfigPath(); err == nil {
		t.Error("ConfigPath() with invalid config JSON = nil, want error")
	}
}

func TestRemote_registryClient_StaticCredentialScopedToRegistryHost(t *testing.T) {
	t.Run("username and password override store on registry host case-insensitively", func(t *testing.T) {
		const (
			cliUser = "cli-user"
			cliPass = "cli-pass"
		)
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(cliUser+":"+cliPass))
		var gotAuth string
		registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != wantAuth {
				w.Header().Set("Www-Authenticate", `Basic realm="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			gotAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
		}))
		defer registry.Close()

		registryURL, err := url.Parse(registry.URL)
		if err != nil {
			t.Fatal(err)
		}
		configPath := writeTestAuthConfig(t, map[string]credentials.Credential{
			registryURL.Host: {Username: "store-user", Password: "store-pass"},
		})
		opts := Remote{
			Username:  cliUser,
			Secret:    cliPass,
			Configs:   []string{configPath},
			plainHTTP: plainHTTPEnabled,
		}
		client, err := newTestAuthClient(t, &opts, registryURL.Host, true)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v", err)
		}

		// Case-insensitive host lookup returns static CLI credential.
		gotCred, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: strings.ToUpper(registryURL.Host)})
		if err != nil {
			t.Fatalf("CredentialFunc() error = %v", err)
		}
		wantCred := credentials.Credential{Username: cliUser, Password: cliPass}
		if gotCred != wantCred {
			t.Fatalf("CredentialFunc() = %+v, want %+v", gotCred, wantCred)
		}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, registry.URL+"/v2/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do() error = %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
		}
		if gotAuth != wantAuth {
			t.Fatalf("registry received Authorization %q, want %q", gotAuth, wantAuth)
		}
	})

	t.Run("identity token is used on registry host", func(t *testing.T) {
		const (
			idToken     = "cli-identity-token"
			accessToken = "issued-access-token"
		)
		var (
			gotRefreshToken string
			gotBearerAuth   string
		)
		var registryURL string
		registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/oauth2/token":
				if err := r.ParseForm(); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				gotRefreshToken = r.Form.Get("refresh_token")
				if gotRefreshToken != idToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"access_token":%q}`, accessToken)
			case "/v2/":
				if r.Header.Get("Authorization") != "Bearer "+accessToken {
					w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="%s/oauth2/token",service="registry"`, registryURL))
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				gotBearerAuth = r.Header.Get("Authorization")
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer registry.Close()
		registryURL = registry.URL

		parsedURL, err := url.Parse(registry.URL)
		if err != nil {
			t.Fatal(err)
		}
		configPath := writeTestAuthConfig(t, map[string]credentials.Credential{
			parsedURL.Host: {Username: "store-user", Password: "store-pass"},
		})
		opts := Remote{
			Secret:    idToken,
			Configs:   []string{configPath},
			plainHTTP: plainHTTPEnabled,
		}
		client, err := newTestAuthClient(t, &opts, parsedURL.Host, true)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v", err)
		}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, registry.URL+"/v2/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do() error = %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
		}
		if gotRefreshToken != idToken {
			t.Fatalf("token endpoint received refresh_token %q, want %q", gotRefreshToken, idToken)
		}
		if gotBearerAuth != "Bearer "+accessToken {
			t.Fatalf("registry received Authorization %q, want %q", gotBearerAuth, "Bearer "+accessToken)
		}
	})
}

func TestRemote_registryClient_CrossHostUploadLocationUsesStore(t *testing.T) {
	const (
		cliUser     = "cli-user"
		cliPass     = "cli-pass"
		uploadUser  = "upload-user"
		uploadPass  = "upload-pass"
		sessionPath = "/v2/test/blobs/uploads/session"
	)
	cliAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(cliUser+":"+cliPass))
	uploadStoreAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(uploadUser+":"+uploadPass))
	blob := []byte("cross-host-upload-payload")
	blobDesc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(blob),
		Size:      int64(len(blob)),
	}

	runUploadTest := func(t *testing.T, withStoreCred bool) {
		t.Helper()
		var (
			mu         sync.Mutex
			uploadAuth []string
			gotBlob    []byte
		)
		uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			mu.Lock()
			uploadAuth = append(uploadAuth, authHeader)
			mu.Unlock()
			if !withStoreCred || authHeader != uploadStoreAuth {
				w.Header().Set("Www-Authenticate", `Basic realm="uploads"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var err error
			gotBlob, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll() error = %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Docker-Content-Digest", blobDesc.Digest.String())
			w.WriteHeader(http.StatusCreated)
		}))
		defer uploadServer.Close()

		var registryAuth []string
		registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			mu.Lock()
			registryAuth = append(registryAuth, authHeader)
			mu.Unlock()
			if authHeader != cliAuth {
				w.Header().Set("Www-Authenticate", `Basic realm="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/v2/test/blobs/uploads/" {
				w.Header().Set("Location", uploadServer.URL+sessionPath)
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.WriteHeader(http.StatusForbidden)
		}))
		defer registryServer.Close()

		registryURL, err := url.Parse(registryServer.URL)
		if err != nil {
			t.Fatal(err)
		}
		uploadURL, err := url.Parse(uploadServer.URL)
		if err != nil {
			t.Fatal(err)
		}

		storeAuths := map[string]credentials.Credential{}
		if withStoreCred {
			storeAuths[uploadURL.Host] = credentials.Credential{Username: uploadUser, Password: uploadPass}
		}
		opts := Remote{
			Username:  cliUser,
			Secret:    cliPass,
			Configs:   []string{writeTestAuthConfig(t, storeAuths)},
			plainHTTP: plainHTTPEnabled,
		}
		repo, err := opts.NewRepository(registryURL.Host+"/test", Common{}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}

		pushErr := repo.Blobs().Push(t.Context(), blobDesc, bytes.NewReader(blob))
		if withStoreCred {
			if pushErr != nil {
				t.Fatalf("Blobs().Push() error = %v", pushErr)
			}
			if !bytes.Equal(gotBlob, blob) {
				t.Fatalf("uploaded blob = %q, want %q", gotBlob, blob)
			}
			if len(uploadAuth) < 2 || uploadAuth[len(uploadAuth)-1] != uploadStoreAuth {
				t.Fatalf("upload host authorizations = %v, want final auth %q", uploadAuth, uploadStoreAuth)
			}
		} else {
			if !errors.Is(pushErr, auth.ErrBasicCredentialNotFound) {
				t.Fatalf("Blobs().Push() error = %v, want %v", pushErr, auth.ErrBasicCredentialNotFound)
			}
		}

		for i, got := range uploadAuth {
			if got == cliAuth {
				t.Fatalf("upload host request %d leaked static CLI credential", i)
			}
		}
		if len(registryAuth) == 0 || registryAuth[len(registryAuth)-1] != cliAuth {
			t.Fatalf("registry authorizations = %v, want final auth %q", registryAuth, cliAuth)
		}
	}

	t.Run("uses store credential for upload host", func(t *testing.T) {
		runUploadTest(t, true)
	})
	t.Run("does not leak static credential when store has no entry", func(t *testing.T) {
		runUploadTest(t, false)
	})
}

func TestRemote_registryClient_RedirectToOtherHostUsesStore(t *testing.T) {
	const (
		cliUser      = "cli-user"
		cliPass      = "cli-pass"
		redirectUser = "redirect-user"
		redirectPass = "redirect-pass"
	)
	cliAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(cliUser+":"+cliPass))
	redirectStoreAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(redirectUser+":"+redirectPass))

	var (
		mu           sync.Mutex
		redirectAuth []string
	)
	redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		mu.Lock()
		redirectAuth = append(redirectAuth, authHeader)
		mu.Unlock()
		if authHeader != redirectStoreAuth {
			w.Header().Set("Www-Authenticate", `Basic realm="redirect-target"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectServer.Close()

	sourceServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != cliAuth {
			w.Header().Set("Www-Authenticate", `Basic realm="source"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, redirectServer.URL+"/blob", http.StatusFound)
	}))
	defer sourceServer.Close()

	sourceURL, err := url.Parse(sourceServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	redirectURL, err := url.Parse(redirectServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	configPath := writeTestAuthConfig(t, map[string]credentials.Credential{
		redirectURL.Host: {Username: redirectUser, Password: redirectPass},
	})
	opts := Remote{
		Username:  cliUser,
		Secret:    cliPass,
		Configs:   []string{configPath},
		plainHTTP: plainHTTPEnabled,
	}

	t.Run("automatic redirect never sends static credential", func(t *testing.T) {
		mu.Lock()
		redirectAuth = nil
		mu.Unlock()

		client, err := newTestAuthClient(t, &opts, sourceURL.Host, true)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v", err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, sourceServer.URL+"/v2/test/blobs/sha256:deadbeef", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do() error = %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
		}
		mu.Lock()
		gotAuths := append([]string(nil), redirectAuth...)
		mu.Unlock()
		for i, got := range gotAuths {
			if got != "" {
				t.Fatalf("redirect target request %d received unexpected Authorization %q", i, got)
			}
		}
	})

	t.Run("redirect target host resolves credential from store", func(t *testing.T) {
		mu.Lock()
		redirectAuth = nil
		mu.Unlock()

		client, err := newTestAuthClient(t, &opts, sourceURL.Host, true)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v", err)
		}
		gotCred, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: redirectURL.Host})
		if err != nil {
			t.Fatalf("CredentialFunc() error = %v", err)
		}
		wantCred := credentials.Credential{Username: redirectUser, Password: redirectPass}
		if gotCred != wantCred {
			t.Fatalf("CredentialFunc() = %+v, want %+v", gotCred, wantCred)
		}

		// Simulate a client following the redirect target URL with the same auth.Client.
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, redirectServer.URL+"/blob", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("client.Do() error = %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
		}
		mu.Lock()
		gotAuths := append([]string(nil), redirectAuth...)
		mu.Unlock()
		if len(gotAuths) < 2 || gotAuths[len(gotAuths)-1] != redirectStoreAuth {
			t.Fatalf("redirect target authorizations = %v, want final auth %q", gotAuths, redirectStoreAuth)
		}
		for i, got := range gotAuths {
			if got == cliAuth {
				t.Fatalf("redirect target request %d leaked static CLI credential", i)
			}
		}
	})
}

func TestRemote_registryClient_DockerIOAliasScoping(t *testing.T) {
	cliCred := credentials.Credential{Username: "cli-user", Password: "cli-pass"}
	hubStoreCred := credentials.Credential{Username: "hub-store-user", Password: "hub-store-pass"}
	otherStoreCred := credentials.Credential{Username: "other-store-user", Password: "other-store-pass"}

	configPath := writeTestAuthConfig(t, map[string]credentials.Credential{
		"https://index.docker.io/v1/": hubStoreCred,
		"other.example":               otherStoreCred,
	})
	opts := Remote{
		Username:  cliCred.Username,
		Secret:    cliCred.Password,
		Configs:   []string{configPath},
		plainHTTP: plainHTTPNotSpecified,
	}

	for _, regName := range []string{"docker.io", "registry-1.docker.io"} {
		t.Run("NewRegistry/"+regName, func(t *testing.T) {
			reg, err := opts.NewRegistry(regName, Common{}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatalf("NewRegistry() error = %v", err)
			}
			client, ok := reg.Client.(*auth.Client)
			if !ok {
				t.Fatalf("client has type %T, want *auth.Client", reg.Client)
			}
			// auth.Client passes Docker Hub as docker.io, lower-cased.
			for _, lookup := range []string{"docker.io", "registry-1.docker.io"} {
				got, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: lookup})
				if err != nil {
					t.Fatalf("CredentialFunc(%q) error = %v", lookup, err)
				}
				if got != cliCred {
					t.Fatalf("CredentialFunc(%q) = %+v, want %+v", lookup, got, cliCred)
				}
			}
			gotOther, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: "other.example"})
			if err != nil {
				t.Fatalf("CredentialFunc(other.example) error = %v", err)
			}
			if gotOther != otherStoreCred {
				t.Fatalf("CredentialFunc(other.example) = %+v, want %+v", gotOther, otherStoreCred)
			}
		})
	}

	t.Run("client of docker.io", func(t *testing.T) {
		client, err := newTestAuthClient(t, &opts, "docker.io", false)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v", err)
		}
		got, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: "registry-1.docker.io"})
		if err != nil {
			t.Fatalf("CredentialFunc() error = %v", err)
		}
		if got != cliCred {
			t.Fatalf("CredentialFunc() = %+v, want %+v", got, cliCred)
		}
	})

	t.Run("other registry falls back to docker hub store entry", func(t *testing.T) {
		client, err := newTestAuthClient(t, &opts, "other.example", false)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v", err)
		}
		for _, lookup := range []string{"registry-1.docker.io", "docker.io"} {
			got, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: lookup})
			if err != nil {
				t.Fatalf("CredentialFunc(%q) error = %v", lookup, err)
			}
			if got != hubStoreCred {
				t.Fatalf("CredentialFunc(%q) = %+v, want %+v", lookup, got, hubStoreCred)
			}
		}
	})
}

func TestRemote_registryClient_CredentialStoreError(t *testing.T) {
	invalidConfig := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(invalidConfig, []byte(`{invalid`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	t.Run("empty CLI credential fails fast on invalid config", func(t *testing.T) {
		opts := Remote{Configs: []string{invalidConfig}}
		if _, err := newTestAuthClient(t, &opts, "registry.example", false); err == nil {
			t.Fatal("newTestAuthClient() error = nil, want invalid config error")
		}
	})

	// Like the containers configuration path, other hosts then get no
	// credential instead of the store error.
	t.Run("static CLI credential is kept for its host", func(t *testing.T) {
		want := credentials.Credential{Username: "cli-user", Password: "cli-pass"}
		opts := Remote{
			Username: want.Username,
			Secret:   want.Password,
			Configs:  []string{invalidConfig},
		}
		client, err := newTestAuthClient(t, &opts, "registry.example", false)
		if err != nil {
			t.Fatalf("newTestAuthClient() error = %v, want nil when static credential is set", err)
		}
		got, err := client.CredentialFunc(t.Context(), properties.Resource{Registry: "registry.example"})
		if err != nil {
			t.Fatalf("CredentialFunc(registry.example) error = %v", err)
		}
		if got != want {
			t.Fatalf("CredentialFunc(registry.example) = %+v, want %+v", got, want)
		}
		got, err = client.CredentialFunc(t.Context(), properties.Resource{Registry: "other.example"})
		if err != nil {
			t.Fatalf("CredentialFunc(other.example) error = %v", err)
		}
		if !got.IsEmpty() {
			t.Fatalf("CredentialFunc(other.example) = %+v, want an empty credential", got)
		}
	})
}

func TestRemote_headerSetsUserAgent(t *testing.T) {
	for _, flag := range []string{"User-Agent: custom/1.0", "user-agent: custom/1.0"} {
		t.Run(flag, func(t *testing.T) {
			useEmptyContainersConfig(t)
			received := make(chan []string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case received <- r.Header.Values("User-Agent"):
				default:
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			serverURL, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}

			opts := Remote{plainHTTP: plainHTTPEnabled, headerFlags: []string{flag}}
			if err := opts.parseCustomHeaders(); err != nil {
				t.Fatal(err)
			}
			reg, err := opts.NewRegistry(serverURL.Host, Common{}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if err := reg.Ping(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got, want := <-received, "custom/1.0"; len(got) != 1 || got[0] != want {
				t.Errorf("User-Agent = %q, want only %q", got, want)
			}
		})
	}
}

func TestRemote_ModifyError_errResponse(t *testing.T) {
	errResp := &errcode.ErrorResponse{
		URL:        &url.URL{Host: "registry.example"},
		StatusCode: http.StatusMethodNotAllowed,
	}
	tests := []struct {
		name               string
		err                error
		wantRecommendation string
	}{
		{"bare ErrorResponse", errResp, ""},
		{
			"keeps the recommendation of a wrapping Error",
			&oerrors.Error{
				Err:            fmt.Errorf("failed to stream stdin to destination: %w", errResp),
				Recommendation: "push from a file instead",
			},
			"push from a file instead",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			modified, got := (&Remote{}).ModifyError(cmd, tt.err)
			if !modified {
				t.Fatalf("Remote.ModifyError() modified = false, want true")
			}
			var gotErr *oerrors.Error
			if !errors.As(got, &gotErr) {
				t.Fatalf("Remote.ModifyError() error = %T, want *oerrors.Error", got)
			}
			if gotErr.Err.Error() != errResp.Error() {
				t.Errorf("Remote.ModifyError() Err = %v, want %v", gotErr.Err, errResp)
			}
			if gotErr.Recommendation != tt.wantRecommendation {
				t.Errorf("Remote.ModifyError() Recommendation = %q, want %q", gotErr.Recommendation, tt.wantRecommendation)
			}
			if cmd.ErrPrefix() != oerrors.RegistryErrorPrefix {
				t.Errorf("error prefix = %q, want %q", cmd.ErrPrefix(), oerrors.RegistryErrorPrefix)
			}
		})
	}
}

func TestRemote_ModifyError_keepsCredentialRecommendation(t *testing.T) {
	want := `Log in with "oras login registry.example.com"`
	err := &oerrors.Error{
		Err:            fmt.Errorf("failed to prepare repository: %w", auth.ErrBasicCredentialNotFound),
		Recommendation: want,
	}
	modified, got := (&Remote{}).ModifyError(&cobra.Command{}, err)
	if !modified {
		t.Fatal("Remote.ModifyError() modified = false, want true")
	}
	var gotErr *oerrors.Error
	if !errors.As(got, &gotErr) {
		t.Fatalf("Remote.ModifyError() error = %T, want *oerrors.Error", got)
	}
	if gotErr.Recommendation != want {
		t.Errorf("Remote.ModifyError() Recommendation = %q, want %q", gotErr.Recommendation, want)
	}
}

func TestRemote_DecorateCredentialError_trimsRequestLine(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Www-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	opts := Remote{
		Configs:   []string{writeTestAuthConfig(t, nil)},
		plainHTTP: plainHTTPEnabled,
	}
	repo, err := opts.NewRepository(u.Host+"/test", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	_, err = repo.Resolve(t.Context(), "v1")
	if !errors.Is(err, auth.ErrBasicCredentialNotFound) {
		t.Fatalf("Resolve() error = %v, want %v", err, auth.ErrBasicCredentialNotFound)
	}
	decorated := opts.DecorateCredentialError(fmt.Errorf("Error from source registry for %q: %w", u.Host+"/test:v1", err))

	want := fmt.Sprintf("Error from source registry for %q: %v", u.Host+"/test:v1", auth.ErrBasicCredentialNotFound)
	if got := decorated.Err.Error(); got != want {
		t.Errorf("DecorateCredentialError().Err = %q, want %q", got, want)
	}
	var reqErr *errcode.RequestError
	if !errors.As(decorated.Err, &reqErr) || reqErr.URL.Host != u.Host {
		t.Errorf("errors.As(DecorateCredentialError().Err, *errcode.RequestError) = %v, want the request to %s", reqErr, u.Host)
	}
}

func TestRemote_DecorateCredentialError_keepsOneRecommendation(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Www-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	opts := Remote{
		Configs:   []string{writeTestAuthConfig(t, nil)},
		plainHTTP: plainHTTPEnabled,
	}
	repo, err := opts.NewRepository(u.Host+"/test", Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	_, err = repo.Resolve(t.Context(), "v1")
	if !errors.Is(err, auth.ErrBasicCredentialNotFound) {
		t.Fatalf("Resolve() error = %v, want %v", err, auth.ErrBasicCredentialNotFound)
	}
	// A command can attach its own recommendation before the error reaches
	// the remote handler, as oras push does for "-".
	const rec = `specify a name via --stdin-name`
	decorated := opts.DecorateCredentialError(&oerrors.Error{Err: err, Recommendation: rec})

	if decorated.Recommendation != rec {
		t.Errorf("DecorateCredentialError().Recommendation = %q, want %q", decorated.Recommendation, rec)
	}
	if got := strings.Count(decorated.Error(), rec); got != 1 {
		t.Errorf("DecorateCredentialError().Error() = %q, has the recommendation %d times, want 1", decorated.Error(), got)
	}
	if want := auth.ErrBasicCredentialNotFound.Error() + "\n" + rec; decorated.Error() != want {
		t.Errorf("DecorateCredentialError().Error() = %q, want %q", decorated.Error(), want)
	}
}
