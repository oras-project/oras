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
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	remoteconfig "github.com/oras-project/oras-go/v3/registry/remote/config"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/policy"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/oras-project/oras-go/v3/registry/remote/signature"
	"github.com/sirupsen/logrus"
	"oras.land/oras/internal/logutil"
	onet "oras.land/oras/internal/net"
	"oras.land/oras/internal/version"
)

// ContainersConfigEnv is the environment variable that enables the
// experimental containers configuration support. When it is set to a true
// value ("1", "true", ...), registry access is configured from the container
// ecosystem files in their default locations, as podman and buildah are:
//
//   - registries.conf: aliases, blocked registries, location rewrites,
//     mirrors, insecure, token-flow, referrers-api and blocked-realm-prefixes
//   - certs.d: per-registry CA and client certificates
//   - auth.json: credentials, after the oras credential store
//   - policy.json and registries.d: pull policy and signedBy verification
//
// Command line flags take precedence over the files.
const ContainersConfigEnv = "ORAS_EXPERIMENTAL_CONTAINERS_CONFIG"

// containersConfigEnabled reports whether ContainersConfigEnv is set to a true
// value.
func containersConfigEnabled() bool {
	enabled, _ := strconv.ParseBool(os.Getenv(ContainersConfigEnv))
	return enabled
}

// loadContainersConfigs loads the containers configuration files once per
// process. Missing files are skipped; a file that cannot be parsed is an
// error.
var loadContainersConfigs = sync.OnceValues(func() (*remoteconfig.Configs, error) {
	configs, err := remoteconfig.LoadConfigs()
	if err != nil {
		return nil, fmt.Errorf("failed to load containers configuration: %w", err)
	}
	return configs, nil
})

// containersCredentialStore returns the credentials from Docker config.json
// and containers auth.json to fall back on after the oras credential store,
// or nil when --registry-config selects the credential files.
func (remo *Remote) containersCredentialStore(configs *remoteconfig.Configs) credentials.Store {
	if len(remo.Configs) != 0 {
		return nil
	}
	store, err := configs.CredentialStore(credentials.StoreOptions{})
	if err != nil {
		// No credential file was found.
		return nil
	}
	return store
}

// newConfiguredRepository assembles a remote repository configured from the
// containers configuration files.
func (remo *Remote) newConfiguredRepository(reference string, common Common, logger logrus.FieldLogger) (*remote.Repository, error) {
	configs, err := loadContainersConfigs()
	if err != nil {
		return nil, err
	}
	props, err := configs.RegistryProperties(reference)
	if err != nil {
		if errors.Is(err, errdef.ErrInvalidReference) {
			return nil, fmt.Errorf("%q: %w", reference, err)
		}
		return nil, err
	}
	fallbackStore := remo.containersCredentialStore(configs)
	evaluator, err := containersPolicyEvaluator(configs)
	if err != nil {
		return nil, err
	}

	// The builder's client carries the CLI flags. Mirrors keep the clients
	// built from their own registries.conf entries.
	builder, err := remo.configuredClientBuilder(props, common, logger, fallbackStore)
	if err != nil {
		return nil, err
	}
	builder.PolicyEvaluator = evaluator
	repo, err := builder.NewRepository(props)
	if err != nil {
		return nil, err
	}

	registry := repo.Registry.Reference.Registry
	// Share one warning handler per registry across the clients of this
	// command, matching the builder's per-registry deduplication.
	repo.Registry.HandleWarning = remo.warningHandler(registry, logger)
	repo.SkipReferrersGC = true
	// The --distribution-spec flag takes precedence over referrers-api in
	// registries.conf.
	if remo.ReferrersAPI != ReferrersStateUnknown {
		repo.SetReferrersCapability(remo.ReferrersAPI == ReferrersStateSupported)
	}
	return repo, nil
}

// newConfiguredRegistry assembles a remote registry configured from the
// containers configuration files. Only the entries that apply to the registry
// host are used, and the registry is not rewritten, so that credentials are
// stored under the name given on the command line.
func (remo *Remote) newConfiguredRegistry(registry string, common Common, logger logrus.FieldLogger) (*remote.Registry, error) {
	configs, err := loadContainersConfigs()
	if err != nil {
		return nil, err
	}
	reg, err := remote.NewRegistry(registry)
	if err != nil {
		return nil, err
	}
	props, err := registryHostProperties(configs, reg.Reference)
	if err != nil {
		return nil, err
	}
	builder, err := remo.configuredClientBuilder(props, common, logger, remo.containersCredentialStore(configs))
	if err != nil {
		return nil, err
	}
	configured, err := builder.NewRegistry(props)
	if err != nil {
		return nil, err
	}
	configured.HandleWarning = remo.warningHandler(configured.Reference.Registry, logger)
	return configured, nil
}

// configuredClientBuilder returns a ClientBuilder whose client already applies
// the CLI flags for the primary registry in props. Flags are written onto
// props.Transport after the registries.conf and certs.d values. Mirrors keep
// their own transport and do not receive the primary credential or --plain-http.
func (remo *Remote) configuredClientBuilder(props *properties.Registry, common Common, logger logrus.FieldLogger, fallbackStore credentials.Store) (*remote.ClientBuilder, error) {
	if props.Attributes.TokenFlow == properties.TokenFlowDefault {
		// Keep the distribution-spec token flow that oras uses without the
		// containers configuration, for mirrors too.
		props.Attributes.TokenFlow = properties.TokenFlowDistribution
	}
	// Remember registries.conf insecure before CLI flags overwrite it. A host
	// marked insecure there, or --insecure, enables the HTTP fallback for the
	// primary registry, matching podman.
	confInsecure := props.Transport.Insecure
	remo.applyPrimaryTransportFlags(&props.Transport)
	// PlainHTTP is set before Build. Origin scoping reads the scheme from it.
	props.Transport.PlainHTTP = remo.configuredPlainHTTP(props.Reference.Registry, confInsecure)
	for i := range props.Mirrors {
		mirror := &props.Mirrors[i]
		// --plain-http applies only to the primary registry. A mirror uses
		// localhost auto-detection and its own insecure fallback.
		mirror.Transport.PlainHTTP = remo.configuredMirrorPlainHTTP(mirror.Location, mirror.Transport.Insecure)
	}

	return remo.newClientBuilder(props, common, logger, fallbackStore)
}

// configuredPlainHTTP reports whether the primary registry should use plain
// HTTP. Localhost keeps its auto-detection. An insecure host (--insecure, or
// insecure in registries.conf) tries unverified HTTPS first and falls back to
// HTTP when the peer replies with plaintext, or when the reference has no
// port, HTTPS on 443 cannot be dialed, and HTTP on port 80 answers /v2/. An
// explicit --plain-http in either direction, or an https:// reference, skips
// the probe. confInsecure reports whether registries.conf marks the host
// insecure. The decision is cached per host for this command. A fallback that
// only --insecure allowed is a downgrade: it prints one warning per host and
// its credentials are refused. A host registries.conf already marks insecure
// falls back the same way with or without --insecure, so it is not one.
func (remo *Remote) configuredPlainHTTP(registry string, confInsecure bool) bool {
	if remo.isPlainHTTP(registry) {
		return true
	}
	if _, enforced := remo.PlainHTTPFlag(); enforced {
		return false
	}
	if remo.forceTLS || (!confInsecure && !remo.Insecure) {
		return false
	}
	plain := remo.insecureRegistryUsesPlainHTTP(registry)
	if plain && remo.Insecure && !confInsecure {
		remo.recordInsecureDowngrade(registry)
	}
	return plain
}

// recordInsecureDowngrade remembers that --insecure moved registry to plain
// HTTP, so that its credentials are refused, and prints a warning the first
// time for this command.
func (remo *Remote) recordInsecureDowngrade(registry string) {
	cache := remo.insecurePlainHTTP
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.downgraded[registry] {
		return
	}
	if cache.downgraded == nil {
		cache.downgraded = make(map[string]bool)
	}
	cache.downgraded[registry] = true
	out := remo.warnOut
	if out == nil {
		out = os.Stderr
	}
	_, _ = fmt.Fprintf(out, "WARNING! %s does not support HTTPS; using plain HTTP because --%sinsecure is set.\n", registry, remo.flagPrefix)
}

// insecureDowngraded reports whether --insecure moved registry to plain HTTP
// for this command. An explicit --plain-http is not a downgrade.
func (remo *Remote) insecureDowngraded(registry string) bool {
	cache := remo.insecurePlainHTTP
	if cache == nil {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.downgraded[registry]
}

// downgradedCredentialError refuses to send credentials or --header values to
// registry over a plain HTTP connection that --insecure fell back to.
func (remo *Remote) downgradedCredentialError(registry string) error {
	return fmt.Errorf("refusing to send credentials or --%sheader values to %s over plain HTTP: the registry does not support HTTPS and --%sinsecure fell back to HTTP; add --%splain-http to send them over plain HTTP", remo.flagPrefix, registry, remo.flagPrefix, remo.flagPrefix)
}

// downgradedCredentialGuard refuses stored credentials for the registry that
// --insecure moved to plain HTTP. Anonymous lookups and other hosts, such as
// mirrors, pass through. The credential store is only asked when a registry
// challenges a request, so anonymous requests still fall back freely.
type downgradedCredentialGuard struct {
	credentials.Getter
	registry string
	refusal  error
}

// newDowngradedCredentialGuard wraps store so that registry's credentials are
// refused with refusal. The registry is matched under the key oras-go looks
// up: lowercase, without the default HTTP port, and with Docker Hub mapped to
// its legacy key.
func newDowngradedCredentialGuard(store credentials.Getter, registry string, refusal error) downgradedCredentialGuard {
	key := remote.ServerAddressFromRegistry(strings.TrimSuffix(strings.ToLower(registry), ":80"))
	return downgradedCredentialGuard{Getter: store, registry: key, refusal: refusal}
}

func (g downgradedCredentialGuard) Get(ctx context.Context, serverAddress string) (credentials.Credential, error) {
	cred, err := g.Getter.Get(ctx, serverAddress)
	if err != nil || cred == credentials.EmptyCredential || !g.covers(serverAddress) {
		return cred, err
	}
	return credentials.EmptyCredential, g.refusal
}

// MatchesNamespace keeps the namespace matching of the wrapped store.
func (g downgradedCredentialGuard) MatchesNamespace(serverAddress string) bool {
	matcher, ok := g.Getter.(credentials.NamespaceMatcher)
	return ok && matcher.MatchesNamespace(serverAddress)
}

// covers reports whether serverAddress is the registry or a namespace in it.
func (g downgradedCredentialGuard) covers(serverAddress string) bool {
	n := len(g.registry)
	if len(serverAddress) < n || !strings.EqualFold(serverAddress[:n], g.registry) {
		return false
	}
	return len(serverAddress) == n || serverAddress[n] == '/'
}

// configuredMirrorPlainHTTP reports whether a mirror should use plain HTTP.
// --plain-http applies only to the primary registry. Localhost mirrors keep
// auto-detection. An insecure mirror uses the same HTTPS-then-HTTP probe as
// an insecure primary.
func (remo *Remote) configuredMirrorPlainHTTP(registry string, confInsecure bool) bool {
	if !remo.forceTLS && isLocalhostRegistry(registry) {
		return true
	}
	if !confInsecure {
		return false
	}
	return remo.insecureRegistryUsesPlainHTTP(registry)
}

func isLocalhostRegistry(registry string) bool {
	host, _, _ := net.SplitHostPort(registry)
	return strings.EqualFold(host, "localhost") || strings.EqualFold(registry, "localhost")
}

// insecureProbeTimeout bounds each step of the HTTPS-then-HTTP probe of an
// insecure host. The probe runs once per host per command and uses the same
// dialer and proxy settings as the registry client, including --resolve.
const insecureProbeTimeout = 5 * time.Second

// insecureDirectHeadStart is how long the direct probe runs alone when only
// HTTPS requests to the registry use a proxy.
const insecureDirectHeadStart = time.Second

// insecurePlainHTTPCache stores the per-host HTTP fallback decision. Remote is
// copied by value, so the mutex lives on this pointer rather than on Remote.
type insecurePlainHTTPCache struct {
	mu         sync.Mutex
	hosts      map[string]bool
	downgraded map[string]bool
}

// insecureRegistryUsesPlainHTTP probes registry once: a successful TLS
// handshake keeps HTTPS; a plaintext reply after the TCP connection means the
// host is serving HTTP. Other handshake failures keep HTTPS. If the reference
// has no port and 443 cannot be dialed, HTTP on port 80 is tried next.
func (remo *Remote) insecureRegistryUsesPlainHTTP(registry string) bool {
	if remo.insecurePlainHTTP == nil {
		remo.insecurePlainHTTP = &insecurePlainHTTPCache{hosts: make(map[string]bool)}
	}
	cache := remo.insecurePlainHTTP
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if plain, ok := cache.hosts[registry]; ok {
		return plain
	}
	plain := remo.probeInsecurePlainHTTP(registry)
	cache.hosts[registry] = plain
	return plain
}

func (remo *Remote) probeInsecurePlainHTTP(registry string) bool {
	dial, err := remo.parseResolve(clientDialContext())
	if err != nil {
		return false
	}
	proxy := clientProxy()
	if !proxy.applies("https", insecureProbeAddress(registry)) {
		return probeInsecurePlainHTTP(dial, proxy, registry)
	}
	direct := sync.OnceValue(func() bool {
		return probeInsecurePlainHTTP(dial, nil, registry)
	})
	if !proxy.applies("http", insecureHTTPAddress(registry)) {
		// The client would send HTTP requests directly, so the direct probe
		// decides. The proxy is asked only when the direct route is stuck.
		done := make(chan struct{})
		go func() {
			direct()
			close(done)
		}()
		select {
		case <-done:
			return direct()
		case <-time.After(insecureDirectHeadStart):
		}
	}
	if plain, ok := probeInsecureThroughProxy(dial, proxy, registry); ok {
		return plain
	}
	// A proxy failure must not cause a downgrade, so only a direct answer counts.
	return direct()
}

// clientDialContext returns the same base dialer the registry HTTP client uses.
func clientDialContext() onet.DialFunc {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok && transport.DialContext != nil {
		return transport.DialContext
	}
	return (&net.Dialer{Timeout: insecureProbeTimeout}).DialContext
}

// proxyFunc selects the proxy of a request, as http.Transport.Proxy does.
type proxyFunc func(*http.Request) (*url.URL, error)

// clientProxy returns the same proxy settings the registry HTTP client uses.
func clientProxy() proxyFunc {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		return transport.Proxy
	}
	return http.ProxyFromEnvironment
}

// applies reports whether requests to scheme://address use a proxy.
func (p proxyFunc) applies(scheme, address string) bool {
	if p == nil {
		return false
	}
	proxyURL, err := p(&http.Request{URL: &url.URL{Scheme: scheme, Host: address}})
	return err == nil && proxyURL != nil
}

// probeInsecurePlainHTTP probes registry with a direct TLS handshake. proxy
// applies only to the HTTP request on port 80.
func probeInsecurePlainHTTP(dial onet.DialFunc, proxy proxyFunc, registry string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), insecureProbeTimeout)
	defer cancel()
	host, _ := splitRegistryHostPort(registry)
	conn, err := dial(ctx, "tcp", insecureProbeAddress(registry))
	if err != nil {
		// HTTPS uses 443 and HTTP uses 80 when the reference has no port.
		// A refused 443 dial can still be an HTTP registry on port 80.
		if _, _, splitErr := net.SplitHostPort(registry); splitErr != nil {
			return probeInsecureHTTPRegistry(dial, proxy, host)
		}
		// Keep HTTPS so the later request reports the connection error.
		return false
	}
	defer conn.Close()
	tlsConn := tls.Client(conn, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         host,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		var recordErr tls.RecordHeaderError
		return errors.As(err, &recordErr)
	}
	_ = tlsConn.Close()
	return false
}

// probeInsecureThroughProxy probes registry with requests sent like those of
// the registry client. ok is false when the answers are not conclusive.
func probeInsecureThroughProxy(dial onet.DialFunc, proxy proxyFunc, registry string) (plain, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), insecureProbeTimeout)
	defer cancel()
	var gotConn atomic.Bool
	var connectStatus atomic.Int32
	// A connection is handed out only after the TLS handshake with the registry.
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { gotConn.Store(true) },
	})
	transport := &http.Transport{
		Proxy:             proxy,
		DialContext:       dial,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		DisableKeepAlives: true,
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			connectStatus.Store(int32(resp.StatusCode))
			return nil
		},
	}
	if client, ok := http.DefaultTransport.(*http.Transport); ok {
		transport.ProxyConnectHeader = client.ProxyConnectHeader
		transport.GetProxyConnectHeader = client.GetProxyConnectHeader
	}
	// RoundTrip does not follow redirects, so an answer belongs to its scheme.
	ping := func(scheme, address string) (isRegistry bool, err error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+address+"/v2/", nil)
		if err != nil {
			return false, err
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return false, err
		}
		_ = resp.Body.Close()
		return isRegistryStatus(resp.StatusCode), nil
	}

	httpsAddress, httpAddress := insecureProbeAddress(registry), insecureHTTPAddress(registry)
	isRegistry, err := ping("https", httpsAddress)
	// A registry that asks for a client certificate fails after the handshake.
	// Any other status can be an error page of a proxy that intercepts TLS.
	if isRegistry || (err != nil && gotConn.Load()) {
		return false, true
	}
	// Without an HTTP proxy, this ping would go direct, which is for the direct
	// probe to decide.
	if !proxy.applies("http", httpAddress) {
		return false, false
	}
	// An HTTP answer on the port that failed HTTPS is conclusive. Port 80 is
	// tried only if the proxy could not reach 443, like a refused direct dial.
	// SOCKS has no CONNECT status, only an error of this operation.
	var opErr *net.OpError
	unreachable := connectStatus.Load() >= http.StatusInternalServerError ||
		(errors.As(err, &opErr) && opErr.Op == "socks connect")
	if httpAddress == httpsAddress || unreachable {
		isRegistry, _ = ping("http", httpAddress)
	}
	return isRegistry, isRegistry
}

// isRegistryStatus reports whether a /v2/ response comes from a registry. Only
// 200 or 401 counts, matching podman.
func isRegistryStatus(status int) bool {
	return status == http.StatusOK || status == http.StatusUnauthorized
}

// probeInsecureHTTPRegistry reports whether host serves a registry over HTTP
// on port 80.
func probeInsecureHTTPRegistry(dial onet.DialFunc, proxy proxyFunc, host string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), insecureProbeTimeout)
	defer cancel()
	client := &http.Client{
		Transport: &http.Transport{Proxy: proxy, DialContext: dial},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, "80")+"/v2/", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return isRegistryStatus(resp.StatusCode)
}

// insecureProbeAddress returns the host:port dialed by the insecure probe.
// A registry without a port uses 443. Bracketed IPv6 hosts are unwrapped so
// JoinHostPort does not add a second pair of brackets.
func insecureProbeAddress(registry string) string {
	host, port := splitRegistryHostPort(registry)
	return net.JoinHostPort(host, port)
}

// insecureHTTPAddress returns the host:port of plain HTTP requests to registry.
func insecureHTTPAddress(registry string) string {
	if _, _, err := net.SplitHostPort(registry); err == nil {
		return insecureProbeAddress(registry)
	}
	host, _ := splitRegistryHostPort(registry)
	return net.JoinHostPort(host, "80")
}

func splitRegistryHostPort(registry string) (host, port string) {
	host, port, err := net.SplitHostPort(registry)
	if err != nil {
		return strings.Trim(registry, "[]"), "443"
	}
	return host, port
}

// newClientBuilder returns a ClientBuilder for the primary registry in props.
// Every registry client of the CLI is built with it, with or without the
// containers configuration.
//
// The client certificate and --header values are scoped to the registry origin
// by ClientBuilder (scopeToRegistryOrigin). A request whose URL is any other
// origin, including a cross-origin redirect, receives neither, and the client
// certificate is not presented to an HTTPS proxy. BaseTransport stays an
// *http.Transport carrying the --resolve dialer, so the builder can apply TLS.
// Wrapping it would drop CA, client certificate and insecure settings.
//
// CacheFactory returns this invocation's auth cache. CredentialStore is the
// oras store, followed by fallbackStore when that is set. WarningLogger logs
// registry warnings. UserAgent is oras/<version>. A --header User-Agent
// replaces it for the primary registry only; mirrors keep it. With --debug,
// Logger and SensitiveHeaders carry this client's --header names, so the
// source and destination of oras cp keep their own names.
//
// A non-empty CLI credential is written onto props and applies only to this
// registry. fallbackStore is containers auth.json. Without the containers
// configuration it is nil and that file is not read.
func (remo *Remote) newClientBuilder(props *properties.Registry, common Common, logger logrus.FieldLogger, fallbackStore credentials.Store) (*remote.ClientBuilder, error) {
	cred := remo.Credential()
	downgraded := remo.insecureDowngraded(props.Reference.Registry)
	// Any --header is refused, not only Authorization: Cookie and custom
	// headers such as X-Api-Key can carry secrets too and cannot all be named.
	if downgraded && (!cred.IsEmpty() || len(remo.headers) != 0) {
		return nil, remo.downgradedCredentialError(props.Reference.Registry)
	}
	if !cred.IsEmpty() {
		// ClientBuilder limits this credential to the primary registry host.
		props.Credential = cred
	}

	builder := remote.NewClientBuilder()
	builder.UserAgent = "oras/" + version.GetVersion()
	if values := props.Transport.Header[userAgentHeader]; len(values) != 0 {
		// Mirrors share this builder but do not get --header values, so they
		// keep the default. HeaderFlags replaces it for the primary registry,
		// while Header would add a second User-Agent value.
		delete(props.Transport.Header, userAgentHeader)
		if props.Transport.HeaderFlags == nil { //nolint:staticcheck // SA1019: Header cannot replace UserAgent
			props.Transport.HeaderFlags = map[string]string{} //nolint:staticcheck // SA1019: see above
		}
		props.Transport.HeaderFlags[userAgentHeader] = values[0] //nolint:staticcheck // SA1019: see above
	}
	builder.WarningLogger = logutil.NewSlogLogger(logger)
	if common.Debug {
		builder.Logger = debugSlogLogger(logger)
		builder.SensitiveHeaders = headerNames(remo.headers)
	}

	// BaseTransport stays an *http.Transport so the builder can apply TLS.
	// Wrapping it would drop CA, client certificate and insecure settings.
	base := http.DefaultTransport.(*http.Transport).Clone()
	dial, err := remo.parseResolve(base.DialContext)
	if err != nil {
		return nil, err
	}
	base.DialContext = dial
	builder.BaseTransport = base

	if remo.authCaches == nil {
		remo.authCaches = newAuthCacheStore()
	}
	identity := newCredentialIdentity(cred, props.Reference.Host(), remo.Configs)
	// Mirror clients share this cache too. auth.Cache is keyed by host, and
	// mirror credentials come from the same store, so tokens do not mix.
	builder.CacheFactory = func(string) auth.Cache {
		return remo.authCaches.cache(identity)
	}

	store, storeErr := remo.credentialStore()
	if storeErr != nil {
		if cred.IsEmpty() {
			return nil, storeErr
		}
		// The oras store failed to open. Keep containers auth.json for other
		// hosts, including mirrors, instead of dropping every stored credential.
		if fallbackStore != nil {
			builder.CredentialStore = fallbackStore
		}
	} else {
		if fallbackStore != nil {
			store = credentials.NewStoreWithFallbacks(store, fallbackStore)
		}
		builder.CredentialStore = store
	}
	if downgraded && builder.CredentialStore != nil {
		builder.CredentialStore = newDowngradedCredentialGuard(builder.CredentialStore,
			props.Reference.Registry, remo.downgradedCredentialError(props.Reference.Registry))
	}
	return builder, nil
}

// applyPrimaryTransportFlags merges CLI transport flags into the primary
// registry transport. --ca-file sets CACert, which replaces the system roots,
// and leaves the certs.d CAs in CACerts. --cert-file and --key-file replace
// the certs.d client certificate. --insecure sets Insecure.
// --tls-key-exchange replaces CurvePreferences. --header values go
// to Transport.Header, so a repeated name sends every value, as the default
// client does. A HeaderFlags entry with the same name, compared
// case-insensitively, is removed so that the --header flag wins.
func (remo *Remote) applyPrimaryTransportFlags(transport *properties.Transport) {
	if remo.CACertFilePath != "" {
		transport.CACert = remo.CACertFilePath
	}
	if remo.CertFilePath != "" || remo.KeyFilePath != "" {
		transport.Cert = remo.CertFilePath
		transport.Key = remo.KeyFilePath
	}
	if remo.Insecure {
		transport.Insecure = true
	}
	if len(remo.keyExchanges) > 0 {
		transport.CurvePreferences = slices.Clone(remo.keyExchanges)
	}
	if len(remo.headers) == 0 {
		return
	}
	for name := range remo.headers {
		for key := range transport.HeaderFlags { //nolint:staticcheck // SA1019: stale entries must be removed so the --header flag wins
			if strings.EqualFold(key, name) {
				delete(transport.HeaderFlags, key) //nolint:staticcheck // SA1019: see above
			}
		}
	}
	transport.Header = remo.headers.Clone()
}

// headerNames returns the custom header names configured for this client.
func headerNames(headers http.Header) []string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	return names
}

// registryHostProperties resolves the registries.conf entry and certs.d
// certificates that apply to a registry host. Configs.RegistryProperties
// cannot be used because it requires a repository.
func registryHostProperties(configs *remoteconfig.Configs, ref properties.Reference) (*properties.Registry, error) {
	props := properties.NewRegistryFromReference(ref)
	if rc := configs.RegistriesConfig; rc != nil {
		if rc.IsBlocked(ref.Registry) {
			return nil, fmt.Errorf("%w: %s", remoteconfig.ErrRegistryBlocked, ref.Registry)
		}
		if entry := rc.FindRegistry(ref.Registry); entry != nil {
			props.Transport.Insecure = entry.Insecure
			switch strings.ToLower(entry.TokenFlow) {
			case "":
			case "oauth2":
				props.Attributes.TokenFlow = properties.TokenFlowOAuth2
			case "distribution":
				props.Attributes.TokenFlow = properties.TokenFlowDistribution
			default:
				return nil, fmt.Errorf("invalid token-flow %q for registry %q: must be %q or %q",
					entry.TokenFlow, entry.Prefix, "oauth2", "distribution")
			}
		}
	}
	if len(configs.CertsDirPaths) != 0 {
		certs, err := remoteconfig.LoadCertsDirFromPaths(ref.Host(), configs.CertsDirPaths)
		if err != nil {
			return nil, fmt.Errorf("failed to load certs for %s: %w", ref.Host(), err)
		}
		if certs != nil {
			certs.ApplyToTransport(&props.Transport)
		}
	}
	return props, nil
}

// containersPolicyEvaluator builds the policy.json evaluator, verifying
// signedBy requirements against the registries.d lookaside storage. It returns
// nil when no policy.json was found.
func containersPolicyEvaluator(configs *remoteconfig.Configs) (*policy.Evaluator, error) {
	var opts []policy.EvaluatorOption
	if configs.RegistriesDConfig != nil {
		opts = append(opts, policy.WithSignedByVerifier(signature.NewSignedByVerifierFromConfig(configs.RegistriesDConfig)))
	}
	evaluator, err := configs.PolicyEvaluator(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to load policy.json: %w", err)
	}
	return evaluator, nil
}
