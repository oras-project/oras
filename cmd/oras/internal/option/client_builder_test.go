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
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	remoteconfig "github.com/oras-project/oras-go/v3/registry/remote/config"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/sirupsen/logrus"
)

// useClientBuilder enables ClientBuilder for the default registry path and
// leaves the containers configuration disabled.
func useClientBuilder(t *testing.T) {
	t.Helper()
	t.Setenv(ClientBuilderEnv, "true")
	t.Setenv(ContainersConfigEnv, "")
}

func TestClientBuilderEnabled(t *testing.T) {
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
			t.Setenv(ClientBuilderEnv, tt.value)
			if got := clientBuilderEnabled(); got != tt.want {
				t.Errorf("clientBuilderEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRemote_containersConfigWinsOverClientBuilder(t *testing.T) {
	useContainersConfig(t, rewriteRegistriesConf)
	t.Setenv(ClientBuilderEnv, "true")
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if got, want := repo.Reference().Registry, "localhost:5000"; got != want {
		t.Errorf("registry = %q, want %q: %s must win when both variables are set", got, want, ContainersConfigEnv)
	}
	if got, want := repo.Reference().Repository, "real/app"; got != want {
		t.Errorf("repository = %q, want %q", got, want)
	}
}

func TestRemote_clientBuilderIgnoresContainersFiles(t *testing.T) {
	useClientBuilder(t)
	setContainersConfigLoader(t, func() (*remoteconfig.Configs, error) {
		return nil, errors.New("containers configuration must not be loaded")
	})

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dockerDir := filepath.Join(home, ".docker")
	if err := os.MkdirAll(dockerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", dockerDir)

	configDir := filepath.Join(home, ".config", "containers")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "registries.conf"), []byte(rewriteRegistriesConf), 0o600); err != nil {
		t.Fatal(err)
	}
	authValue := base64.StdEncoding.EncodeToString([]byte("authuser:authpass"))
	authJSON := fmt.Sprintf("{\"auths\":{%q:{\"auth\":%q}}}\n", "containers-auth.example", authValue)
	if err := os.WriteFile(filepath.Join(configDir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var log requestLog
	server := newBlobServer(t, true, "", &log)
	host := serverHost(t, server)
	hostDir := filepath.Join(configDir, "certs.d", certsDirName(host))
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, hostDir, "client.cert", localhostClientCert)
	writeTestFile(t, hostDir, "client.key", testingKey(localhostClientKey))

	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	repo, err := opts.NewRepository("alias.example/team/app", Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if got, want := repo.Reference().Registry, "alias.example"; got != want {
		t.Errorf("registry = %q, want %q: registries.conf must not rewrite the reference", got, want)
	}
	client, ok := repo.Registry.Client.(*auth.Client)
	if !ok {
		t.Fatalf("Client = %T, want *auth.Client", repo.Registry.Client)
	}
	got, err := client.CredentialFunc(context.Background(), properties.Resource{Registry: "containers-auth.example"})
	if err != nil {
		t.Fatalf("CredentialFunc() error = %v", err)
	}
	if got.Username == "authuser" || got.Password == "authpass" {
		t.Errorf("CredentialFunc() = %+v, want containers auth.json to be ignored", got)
	}

	fetchOpts := Remote{Insecure: true, plainHTTP: plainHTTPNotSpecified}
	fetchCharacterizationBlob(t, &fetchOpts, host+"/repo")
	requests := log.all()
	if len(requests) == 0 {
		t.Fatal("no request reached the registry")
	}
	for _, r := range requests {
		if r.clientCertificate != nil {
			t.Error("certs.d client certificate was sent")
		}
	}
}

func TestRemote_clientBuilderPlainHTTP(t *testing.T) {
	useClientBuilder(t)

	t.Run("localhost defaults to plain HTTP", func(t *testing.T) {
		var log requestLog
		server := newBlobServer(t, false, "", &log)
		host := localhostAddress(t, server)
		opts := Remote{
			DistributionSpec: DistributionSpec{ReferrersAPI: ReferrersStateSupported},
			plainHTTP:        plainHTTPNotSpecified,
		}
		repo, err := opts.NewRepository(host+"/repo", Common{}, logrus.New())
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		if !repo.Registry.PlainHTTP {
			t.Error("PlainHTTP = false, want true for localhost")
		}
		if !repo.SkipReferrersGC {
			t.Error("SkipReferrersGC = false, want true")
		}
		if got := repo.ReferrersCapability(); got != properties.ReferrersAPISupported {
			t.Errorf("ReferrersCapability() = %v, want supported", got)
		}
		fetchCharacterizationBlob(t, &opts, host+"/repo")
		if len(log.all()) == 0 {
			t.Fatal("no plain HTTP request reached localhost")
		}

		reg, err := opts.NewRegistry(host, Common{}, logrus.New())
		if err != nil {
			t.Fatalf("NewRegistry() error = %v", err)
		}
		if !reg.PlainHTTP {
			t.Error("registry PlainHTTP = false, want true for localhost")
		}
	})

	t.Run("explicit --plain-http=false wins on localhost", func(t *testing.T) {
		var log requestLog
		server := newBlobServer(t, true, "", &log)
		host := localhostAddress(t, server)
		opts := Remote{Insecure: true, plainHTTP: HTTPSEnabled}
		repo, err := opts.NewRepository(host+"/repo", Common{}, logrus.New())
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		if repo.Registry.PlainHTTP {
			t.Error("PlainHTTP = true, want false when --plain-http=false is set")
		}
		fetchCharacterizationBlob(t, &opts, host+"/repo")
		if len(log.all()) == 0 {
			t.Fatal("no HTTPS request reached localhost")
		}

		reg, err := opts.NewRegistry(host, Common{}, logrus.New())
		if err != nil {
			t.Fatalf("NewRegistry() error = %v", err)
		}
		if reg.PlainHTTP {
			t.Error("registry PlainHTTP = true, want false when --plain-http=false is set")
		}
	})
}

func TestRemote_clientBuilderResolveDifferentPort(t *testing.T) {
	useClientBuilder(t)
	var log requestLog
	server := newBlobServer(t, true, "", &log)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	const name = "resolved.example"
	opts := Remote{
		resolveFlag: []string{fmt.Sprintf("%s:5000:%s:%s", name, u.Hostname(), u.Port())},
		Insecure:    true,
		plainHTTP:   plainHTTPNotSpecified,
	}
	fetchCharacterizationBlob(t, &opts, name+":5000/repo")

	requests := log.all()
	if len(requests) == 0 {
		t.Fatal("no request reached the --resolve target")
	}
	for _, r := range requests {
		if r.host != name+":5000" {
			t.Errorf("Host = %q, want %q", r.host, name+":5000")
		}
	}

	reg, err := opts.NewRegistry(name+":5000", Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	if reg.PlainHTTP {
		t.Error("PlainHTTP = true, want false for a non-localhost --resolve target")
	}
}

func TestRemote_clientBuilderRegistryConfig(t *testing.T) {
	useClientBuilder(t)
	const (
		user = "store-user"
		pass = "store-pass"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tags":["tag"]}`))
	}))
	t.Cleanup(server.Close)

	host := localhostAddress(t, server)
	opts := Remote{
		Configs: []string{writeTestAuthConfig(t, map[string]credentials.Credential{
			host: {Username: user, Password: pass},
		})},
		plainHTTP: plainHTTPNotSpecified,
	}
	listTags(t, &opts, Common{}, host+"/repo")
	if gotAuth != wantAuth {
		t.Errorf("registry received Authorization %q, want the --registry-config credential", gotAuth)
	}

	reg, err := opts.NewRegistry(host, Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	if err := reg.Ping(context.Background()); err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
}

func TestRemote_clientBuilderIdentityToken(t *testing.T) {
	useClientBuilder(t)
	const (
		idToken     = "cli-identity-token"
		accessToken = "issued-access-token"
	)
	var (
		gotRefreshToken string
		gotBearerAuth   string
		realm           string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s",service="registry"`, realm))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			gotBearerAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	host := "localhost:" + serverURL.Port()
	realm = "http://" + host + "/oauth2/token"

	opts := Remote{
		Secret:      idToken,
		resolveFlag: []string{fmt.Sprintf("localhost:%s:%s", serverURL.Port(), serverURL.Hostname())},
		plainHTTP:   plainHTTPNotSpecified,
	}
	reg, err := opts.NewRegistry(host, Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	if err := reg.Ping(context.Background()); err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if gotRefreshToken != idToken {
		t.Errorf("token endpoint received refresh_token %q, want %q", gotRefreshToken, idToken)
	}
	if gotBearerAuth != "Bearer "+accessToken {
		t.Errorf("registry received Authorization %q, want %q", gotBearerAuth, "Bearer "+accessToken)
	}
}

func TestRemote_clientBuilderDistributionTokenFlow(t *testing.T) {
	useClientBuilder(t)
	const accessToken = "dist-access"
	var (
		methods []string
		realm   string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			methods = append(methods, r.Method)
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			user, pass, ok := r.BasicAuth()
			if !ok || user != "dist-user" || pass != "dist-pass" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"token":%q}`, accessToken)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service=%q,scope=%q`, realm, "registry", "repository:repo:pull"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tags":["tag"]}`))
	}))
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	host := "localhost:" + serverURL.Port()
	realm = "http://" + host + "/token"

	opts := Remote{
		Username:    "dist-user",
		Secret:      "dist-pass",
		resolveFlag: []string{fmt.Sprintf("localhost:%s:%s", serverURL.Port(), serverURL.Hostname())},
		plainHTTP:   plainHTTPNotSpecified,
	}
	listTags(t, &opts, Common{}, host+"/repo")
	for _, method := range methods {
		if method != http.MethodGet {
			t.Fatalf("token endpoint methods = %v, want only GET: the distribution flow must be selected", methods)
		}
	}
	if len(methods) == 0 {
		t.Fatal("the token endpoint was not called")
	}
}

// redirectServers starts a registry that redirects its blob request to another
// origin. Each server records the requests it receives.
func redirectServers(t *testing.T, useTLS bool) (registry *httptest.Server, registryLog, redirectLog *requestLog) {
	t.Helper()
	registryLog = &requestLog{}
	redirectLog = &requestLog{}
	redirect := newBlobServer(t, useTLS, "", redirectLog)
	registry = newBlobServer(t, useTLS, redirect.URL, registryLog)
	return registry, registryLog, redirectLog
}

func setSecretHeader(t *testing.T, opts *Remote) {
	t.Helper()
	// The name is repeated: every value must reach the registry and none the
	// redirect origin.
	opts.headerFlags = []string{characterizationHeader + ": secret", characterizationHeader + ": secret-2"}
	if err := opts.parseCustomHeaders(); err != nil {
		t.Fatal(err)
	}
}

// assertCrossOriginRedirect checks that the registry received every --header
// value and, when wantCert is set, the client certificate. The redirect origin
// receives neither.
func assertCrossOriginRedirect(t *testing.T, registryLog, redirectLog *requestLog, wantCert bool) {
	t.Helper()
	wantHeader := []string{"secret", "secret-2"}
	var wantDER []byte
	if wantCert {
		wantDER = localhostClientCertificateDER(t)
	}
	seen := registryLog.all()
	if len(seen) == 0 {
		t.Fatal("no request reached the registry")
	}
	for _, r := range seen {
		got := r.header.Values(characterizationHeader)
		for i := range got {
			got[i] = strings.TrimSpace(got[i])
		}
		if !slices.Equal(got, wantHeader) {
			t.Errorf("registry %s = %q, want %q", characterizationHeader, got, wantHeader)
		}
		if wantCert && !bytes.Equal(r.clientCertificate, wantDER) {
			t.Error("registry request did not include the client certificate")
		}
		if !wantCert && r.clientCertificate != nil {
			t.Error("registry request included a client certificate")
		}
	}
	redirected := redirectLog.all()
	if len(redirected) == 0 {
		t.Fatal("the request was not redirected")
	}
	for _, r := range redirected {
		if values := r.header.Values(characterizationHeader); len(values) != 0 {
			t.Errorf("--header sent to the redirect origin %s: %q", r.host, values)
		}
		if r.clientCertificate != nil {
			t.Errorf("client certificate sent to the redirect origin %s", r.host)
		}
	}
}

// assertOriginScopedTransport fails when the client was built by
// authClientWithProperties. That path wraps the transport in
// registryCredentialTransport. ClientBuilder's scopeToRegistryOrigin uses
// originScopedTransport, which is unexported, so the type name is the check.
func assertOriginScopedTransport(t *testing.T, raw any) {
	t.Helper()
	client, ok := raw.(*auth.Client)
	if !ok {
		t.Fatalf("Client = %T, want *auth.Client", raw)
	}
	if client.Client == nil || client.Client.Transport == nil {
		t.Fatal("client has no transport")
	}
	const want = "*remote.originScopedTransport"
	if got := fmt.Sprintf("%T", client.Client.Transport); got != want {
		t.Fatalf("transport = %s, want %s", got, want)
	}
}

func fetchRedirectedBlob(t *testing.T, opts *Remote, registry *httptest.Server) {
	t.Helper()
	reference := serverHost(t, registry) + "/repo"
	repo, err := opts.NewRepository(reference, Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	assertOriginScopedTransport(t, repo.Registry.Client)
	rc, err := repo.Fetch(context.Background(), characterizationBlobDescriptor())
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("reading the blob: %v", err)
	}
	if !bytes.Equal(got, characterizationBlob) {
		t.Fatalf("blob = %q, want the redirected blob", got)
	}
}

func getRedirectedBlob(t *testing.T, opts *Remote, registry *httptest.Server) {
	t.Helper()
	reg, err := opts.NewRegistry(serverHost(t, registry), Common{}, logrus.New())
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	assertOriginScopedTransport(t, reg.Client)
	client, ok := reg.Client.(*auth.Client)
	if !ok {
		t.Fatalf("Client = %T, want *auth.Client", reg.Client)
	}
	blobURL := registry.URL + "/v2/repo/blobs/" + characterizationBlobDescriptor().Digest.String()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, blobURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if !bytes.Equal(got, characterizationBlob) {
		t.Fatalf("blob = %q, want the redirected blob", got)
	}
}

// TestRemote_clientBuilderCrossOriginRedirect checks that a client built by
// ClientBuilder keeps the client certificate and --header values on the
// registry origin. A redirect to another origin receives neither.
func TestRemote_clientBuilderCrossOriginRedirect(t *testing.T) {
	t.Run("NewRepository", func(t *testing.T) {
		useClientBuilder(t)
		registry, registryLog, redirectLog := redirectServers(t, true)
		opts := clientCertificateFlags(t)
		setSecretHeader(t, &opts)
		fetchRedirectedBlob(t, &opts, registry)
		assertCrossOriginRedirect(t, registryLog, redirectLog, true)
	})

	t.Run("NewRegistry", func(t *testing.T) {
		useClientBuilder(t)
		registry, registryLog, redirectLog := redirectServers(t, true)
		opts := clientCertificateFlags(t)
		setSecretHeader(t, &opts)
		getRedirectedBlob(t, &opts, registry)
		assertCrossOriginRedirect(t, registryLog, redirectLog, true)
	})

	t.Run("plain HTTP header", func(t *testing.T) {
		useClientBuilder(t)
		opts := Remote{plainHTTP: plainHTTPEnabled}
		setSecretHeader(t, &opts)

		t.Run("NewRepository", func(t *testing.T) {
			registry, registryLog, redirectLog := redirectServers(t, false)
			fetchRedirectedBlob(t, &opts, registry)
			assertCrossOriginRedirect(t, registryLog, redirectLog, false)
		})
		t.Run("NewRegistry", func(t *testing.T) {
			registry, registryLog, redirectLog := redirectServers(t, false)
			getRedirectedBlob(t, &opts, registry)
			assertCrossOriginRedirect(t, registryLog, redirectLog, false)
		})
	})

	t.Run("containers-config", func(t *testing.T) {
		t.Setenv(ClientBuilderEnv, "")

		run := func(t *testing.T, registry *httptest.Server, fetch func(*testing.T, *Remote, *httptest.Server)) {
			t.Helper()
			host := serverHost(t, registry)
			// Certificate, key, and CA come from certs.d for this host.
			useContainersConfigWithCertsDir(t, "", host, map[string][]byte{
				"ca.crt":      localhostServerCert,
				"client.cert": localhostClientCert,
				"client.key":  testingKey(localhostClientKey),
			})
			opts := Remote{plainHTTP: plainHTTPNotSpecified}
			setSecretHeader(t, &opts)
			fetch(t, &opts, registry)
		}

		t.Run("NewRepository", func(t *testing.T) {
			registry, registryLog, redirectLog := redirectServers(t, true)
			run(t, registry, fetchRedirectedBlob)
			assertCrossOriginRedirect(t, registryLog, redirectLog, true)
		})
		t.Run("NewRegistry", func(t *testing.T) {
			registry, registryLog, redirectLog := redirectServers(t, true)
			run(t, registry, getRedirectedBlob)
			assertCrossOriginRedirect(t, registryLog, redirectLog, true)
		})
	})
}

func TestRemote_clientBuilderDigestReference(t *testing.T) {
	reference := "localhost:5000/repo@" + digest.FromString("client-builder").String()
	opts := Remote{plainHTTP: plainHTTPNotSpecified}
	logger := logrus.New()

	t.Setenv(ClientBuilderEnv, "")
	t.Setenv(ContainersConfigEnv, "")
	_, wantErr := opts.NewRepository(reference, Common{}, logger)
	if wantErr == nil {
		t.Fatal("NewRepository() error = nil, want an invalid reference")
	}

	useClientBuilder(t)
	_, gotErr := opts.NewRepository(reference, Common{}, logger)
	if gotErr == nil {
		t.Fatal("NewRepository() error = nil, want an invalid reference")
	}
	if !errors.Is(gotErr, errdef.ErrInvalidReference) {
		t.Errorf("NewRepository() error = %v, want %v", gotErr, errdef.ErrInvalidReference)
	}
	if gotErr.Error() != wantErr.Error() {
		t.Errorf("NewRepository() error = %q, want %q", gotErr, wantErr)
	}
}
