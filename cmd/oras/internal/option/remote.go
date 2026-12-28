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
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/credentials"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/credential"
	orasio "oras.land/oras/internal/io"
	onet "oras.land/oras/internal/net"
	"oras.land/oras/internal/repository"
)

// ensureAuthCaches binds the remote to the auth cache store of the current
// command invocation, if one is available.
func (remo *Remote) ensureAuthCaches(common Common) {
	if common.authCaches != nil {
		remo.authCaches = common.authCaches
	}
}

// credentialIdentity identifies the credential source of a client. A static
// credential applies only to the target registry, and the credential store
// serves every other host, so a static credential is identified together with
// its target and the store; without one, the store alone identifies the client.
// The key is held only in memory and is compared directly, so no secret is
// hashed or encoded.
type credentialIdentity struct {
	cred    credentials.Credential
	target  string // set only when cred is non-empty
	configs string
}

// newCredentialIdentity returns the credential identity of a client of the
// given target registry.
func newCredentialIdentity(cred credentials.Credential, registry string, configs []string) credentialIdentity {
	joined := strings.Join(configs, "\x00")
	if !cred.IsEmpty() {
		return credentialIdentity{cred: cred, target: normalizeCredentialHost(registry), configs: joined}
	}
	return credentialIdentity{configs: joined}
}

const (
	caFileFlag                 = "ca-file"
	certFileFlag               = "cert-file"
	keyFileFlag                = "key-file"
	usernameFlag               = "username"
	passwordFlag               = "password"
	passwordFromStdinFlag      = "password-stdin"
	identityTokenFlag          = "identity-token"
	identityTokenFromStdinFlag = "identity-token-stdin"
)

// userAgentHeader is the canonical name of the User-Agent header.
const userAgentHeader = "User-Agent"

// Remote options struct contains flags and arguments specifying one registry.
// Remote implements oerrors.Handler and interface.
type Remote struct {
	DistributionSpec
	CACertFilePath  string
	CertFilePath    string
	KeyFilePath     string
	Insecure        bool
	KeyExchanges    []string
	Configs         []string
	Username        string
	secretFromStdin bool
	Secret          string //nolint:gosec // G117: not a hardcoded secret, this is a CLI option field
	flagPrefix      string

	resolveFlag           []string
	applyDistributionSpec bool
	headerFlags           []string
	headers               http.Header
	keyExchanges          []tls.CurveID
	warned                map[string]func(remote.Warning)
	plainHTTP             func() (plainHTTP bool, enforced bool)
	forceTLS              bool
	warnOut               io.Writer
	store                 credentials.Store
	authCaches            *authCacheStore

	// containersRegistryConfig makes this remote always read containers
	// configuration and registers only the flags that name a host. backup
	// and restore use it because they can talk to more than one registry.
	containersRegistryConfig bool
	insecurePlainHTTP        *insecurePlainHTTPCache
}

// UseContainersRegistryConfig makes backup and restore read containers
// configuration without ORAS_EXPERIMENTAL_CONTAINERS_CONFIG, and registers
// only --registry-config, --resolve and --tls-key-exchange.
func (remo *Remote) UseContainersRegistryConfig() {
	remo.containersRegistryConfig = true
}

// usesContainersConfig reports whether this remote reads registries.conf,
// certs.d, containers auth.json, policy.json and registries.d.
func (remo *Remote) usesContainersConfig() bool {
	return remo.containersRegistryConfig || containersConfigEnabled()
}

// EnableDistributionSpecFlag set distribution specification flag as applicable.
func (remo *Remote) EnableDistributionSpecFlag() {
	remo.applyDistributionSpec = true
}

// ApplyFlags applies flags to a command flag set.
func (remo *Remote) ApplyFlags(fs *pflag.FlagSet) {
	if remo.containersRegistryConfig {
		remo.applyContainersRegistryFlags(fs)
		return
	}
	remo.ApplyFlagsWithPrefix(fs, "", "")
	remo.applyStdinFlags(fs)
}

// applyContainersRegistryFlags registers the flags that remain valid when a
// command can talk to more than one registry. The removed global registry
// flags are registered as hidden so Parse can reject them with a replacement
// instead of cobra's unknown-flag error. plainHTTP reports --plain-http as
// unset, so localhost keeps its plain-HTTP auto-detection.
func (remo *Remote) applyContainersRegistryFlags(fs *pflag.FlagSet) {
	remo.plainHTTP = func() (bool, bool) { return false, false }
	fs.StringSliceVar(&remo.KeyExchanges, tlsKeyExchangeFlag, nil, "TLS key exchanges to offer to the registry, e.g. mlkem1024,secp384r1mlkem1024; Go chooses the preference order among them, not the order given here; default: Go's defaults, which prefer hybrid post-quantum key exchanges")
	fs.StringArrayVar(&remo.resolveFlag, "resolve", nil, "customized DNS for registry, formatted in `host:port:address[:address_port]`, with IPv6 hosts and addresses in brackets")
	fs.StringArrayVar(&remo.Configs, "registry-config", nil, "`path` of the authentication file for registry")
	remo.applyRemovedRegistryFlags(fs)
}

// removedRegistryFlags are the global registry flags that backup and restore
// no longer accept.
var removedRegistryFlags = []string{
	usernameFlag,
	passwordFlag,
	identityTokenFlag,
	passwordFromStdinFlag,
	identityTokenFromStdinFlag,
	"header",
	certFileFlag,
	keyFileFlag,
	caFileFlag,
	"insecure",
	"plain-http",
	"distribution-spec",
}

func (remo *Remote) applyRemovedRegistryFlags(fs *pflag.FlagSet) {
	var unusedString string
	var unusedBool bool
	var unusedStrings []string
	fs.StringVarP(&unusedString, usernameFlag, "u", "", "removed")
	fs.StringVarP(&unusedString, passwordFlag, "p", "", "removed")
	fs.StringVar(&unusedString, identityTokenFlag, "", "removed")
	fs.BoolVar(&unusedBool, passwordFromStdinFlag, false, "removed")
	fs.BoolVar(&unusedBool, identityTokenFromStdinFlag, false, "removed")
	fs.StringArrayVarP(&unusedStrings, "header", "H", nil, "removed")
	fs.StringVar(&unusedString, certFileFlag, "", "removed")
	fs.StringVar(&unusedString, keyFileFlag, "", "removed")
	fs.StringVar(&unusedString, caFileFlag, "", "removed")
	fs.BoolVar(&unusedBool, "insecure", false, "removed")
	fs.BoolVar(&unusedBool, "plain-http", false, "removed")
	fs.StringVar(&unusedString, "distribution-spec", "", "removed")
	for _, name := range removedRegistryFlags {
		_ = fs.MarkHidden(name)
	}
}

func (remo *Remote) rejectRemovedRegistryFlags(cmd *cobra.Command) error {
	var used []string
	for _, name := range removedRegistryFlags {
		if cmd.Flags().Changed(name) {
			used = append(used, "--"+name)
		}
	}
	if len(used) == 0 {
		return nil
	}
	return &oerrors.Error{
		Err:            fmt.Errorf("%s cannot be used with %s: the command can talk to more than one registry", strings.Join(used, ", "), cmd.CommandPath()),
		Recommendation: `Log in with "oras login", pass credentials with --registry-config, and configure TLS, plain HTTP, and referrers support per host in registries.conf and certs.d. Custom headers have no replacement`,
	}
}

func (remo *Remote) applyStdinFlags(fs *pflag.FlagSet) {
	fs.BoolVar(&remo.secretFromStdin, passwordFromStdinFlag, false, "read password from stdin")
	fs.BoolVar(&remo.secretFromStdin, identityTokenFromStdinFlag, false, "read identity token from stdin")
}

// ApplyFlagsWithPrefix applies flags to a command flag set with a prefix string.
// Commonly used for non-unary remote targets.
func (remo *Remote) ApplyFlagsWithPrefix(fs *pflag.FlagSet, prefix, description string) {
	var (
		shortUser     string
		shortPassword string
		shortHeader   string
	)
	if prefix == "" {
		shortUser, shortPassword = "u", "p"
		shortHeader = "H"
	}
	remo.flagPrefix = prefix

	if remo.applyDistributionSpec {
		remo.DistributionSpec.ApplyFlagsWithPrefix(fs, prefix, description)
	}
	fs.StringVarP(&remo.Username, remo.flagPrefix+usernameFlag, shortUser, "", description+"registry username")
	fs.StringVarP(&remo.Secret, remo.flagPrefix+passwordFlag, shortPassword, "", description+"registry password or identity token")
	fs.StringVar(&remo.Secret, remo.flagPrefix+identityTokenFlag, "", description+"registry identity token")
	fs.BoolVar(&remo.Insecure, remo.flagPrefix+"insecure", false, "allow connections to "+description+"SSL registry without certs, falling back to plain HTTP if the registry does not support HTTPS")
	plainHTTPFlagName := remo.flagPrefix + "plain-http"
	plainHTTP := fs.Bool(plainHTTPFlagName, false, "allow insecure connections to "+description+"registry without SSL check")
	remo.plainHTTP = func() (bool, bool) {
		return *plainHTTP, fs.Changed(plainHTTPFlagName)
	}
	fs.StringVar(&remo.CACertFilePath, remo.flagPrefix+caFileFlag, "", "server certificate authority file for the remote "+description+"registry")
	fs.StringVarP(&remo.CertFilePath, remo.flagPrefix+certFileFlag, "", "", "client certificate file for the remote "+description+"registry")
	fs.StringVarP(&remo.KeyFilePath, remo.flagPrefix+keyFileFlag, "", "", "client private key file for the remote "+description+"registry")
	fs.StringSliceVar(&remo.KeyExchanges, remo.flagPrefix+tlsKeyExchangeFlag, nil, "TLS key exchanges to offer to the "+description+"registry, e.g. mlkem1024,secp384r1mlkem1024; Go chooses the preference order among them, not the order given here; default: Go's defaults, which prefer hybrid post-quantum key exchanges")
	fs.StringArrayVar(&remo.resolveFlag, remo.flagPrefix+"resolve", nil, "customized DNS for "+description+"registry, formatted in `host:port:address[:address_port]`, with IPv6 hosts and addresses in brackets")
	fs.StringArrayVar(&remo.Configs, remo.flagPrefix+"registry-config", nil, "`path` of the authentication file for "+description+"registry")
	fs.StringArrayVarP(&remo.headerFlags, remo.flagPrefix+"header", shortHeader, nil, "add custom headers to "+description+"requests")
}

// CheckStdinConflict checks if PasswordFromStdin or IdentityTokenFromStdin of a
// *pflag.FlagSet conflicts with read file from input.
func CheckStdinConflict(flags *pflag.FlagSet) error {
	switch {
	case flags.Changed(passwordFromStdinFlag):
		return oerrors.Usage(fmt.Errorf("`-` read file from input and `--%s` read password from input cannot be both used", passwordFromStdinFlag))
	case flags.Changed(identityTokenFromStdinFlag):
		return oerrors.Usage(fmt.Errorf("`-` read file from input and `--%s` read identity token from input cannot be both used", identityTokenFromStdinFlag))
	}
	return nil
}

// SecretFromStdin reports whether the password or identity token is read from
// stdin, which is then read to the end and cannot be prompted again.
func (remo *Remote) SecretFromStdin() bool {
	return remo.secretFromStdin
}

// Parse tries to read password with optional cmd prompt.
func (remo *Remote) Parse(cmd *cobra.Command) error {
	remo.warnOut = cmd.ErrOrStderr()
	if remo.containersRegistryConfig {
		if err := remo.rejectRemovedRegistryFlags(cmd); err != nil {
			return err
		}
		return remo.parseKeyExchanges()
	}
	usernameAndIDTokenFlags := []string{remo.flagPrefix + usernameFlag, remo.flagPrefix + identityTokenFlag}
	passwordAndIDTokenFlags := []string{remo.flagPrefix + passwordFlag, remo.flagPrefix + identityTokenFlag}
	certFileAndKeyFileFlags := []string{remo.flagPrefix + certFileFlag, remo.flagPrefix + keyFileFlag}
	if cmd.Flags().Lookup(identityTokenFromStdinFlag) != nil {
		usernameAndIDTokenFlags = append(usernameAndIDTokenFlags, identityTokenFromStdinFlag)
		passwordAndIDTokenFlags = append(passwordAndIDTokenFlags, identityTokenFromStdinFlag)
	}
	if cmd.Flags().Lookup(passwordFromStdinFlag) != nil {
		passwordAndIDTokenFlags = append(passwordAndIDTokenFlags, passwordFromStdinFlag)
	}
	if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), usernameAndIDTokenFlags...); err != nil {
		return err
	}
	if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), passwordAndIDTokenFlags...); err != nil {
		return err
	}
	if err := remo.parseCustomHeaders(); err != nil {
		return err
	}
	if err := oerrors.CheckRequiredTogetherFlags(cmd.Flags(), certFileAndKeyFileFlags...); err != nil {
		return err
	}
	if err := remo.parseKeyExchanges(); err != nil {
		return err
	}
	return remo.readSecret(cmd)
}

// readSecret tries to read password or identity token with
// optional cmd prompt.
func (remo *Remote) readSecret(cmd *cobra.Command) error {
	secretFlags := []struct {
		flag      string
		stdinFlag string
	}{
		{identityTokenFlag, identityTokenFromStdinFlag},
		{passwordFlag, passwordFromStdinFlag},
	}
	for _, sf := range secretFlags {
		flagName := remo.flagPrefix + sf.flag
		if cmd.Flags().Changed(flagName) {
			stdinName := remo.flagPrefix + sf.stdinFlag
			if cmd.Flags().Lookup(stdinName) != nil {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "WARNING! Using --%s via the CLI is insecure. Use --%s.\n", flagName, stdinName)
			} else {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "WARNING! Using --%s via the CLI is insecure.\n", flagName)
			}
			return nil
		}
	}
	if remo.secretFromStdin {
		// Prompt for credential
		secret, err := io.ReadAll(orasio.NewContextReader(cmd.Context(), cmd.InOrStdin()))
		if err != nil {
			return &inputReadError{err: err}
		}
		remo.Secret = strings.TrimSuffix(string(secret), "\n")
		remo.Secret = strings.TrimSuffix(remo.Secret, "\r")
	}
	return nil
}

// parseResolve parses resolve flag.
func (remo *Remote) parseResolve(baseDial onet.DialFunc) (onet.DialFunc, error) {
	if len(remo.resolveFlag) == 0 {
		return baseDial, nil
	}

	formatError := func(param, message string) error {
		return fmt.Errorf("failed to parse resolve flag %q: %s", param, message)
	}
	var dialer onet.Dialer
	for _, r := range remo.resolveFlag {
		var host, rest string
		if afterOpen, ok := strings.CutPrefix(r, "["); ok {
			var found bool
			host, rest, found = strings.Cut(afterOpen, "]")
			hostAddr, err := netip.ParseAddr(host)
			if !found || err != nil || !hostAddr.Is6() || hostAddr.Zone() != "" {
				return nil, formatError(r, "invalid host IPv6 address")
			}
			var hasColon bool
			rest, hasColon = strings.CutPrefix(rest, ":")
			if !hasColon {
				return nil, formatError(r, "expecting host:port:address[:address_port]")
			}
		} else {
			var found bool
			host, rest, found = strings.Cut(r, ":")
			if !found {
				return nil, formatError(r, "expecting host:port:address[:address_port]")
			}
		}
		rawHostPort, rawTarget, found := strings.Cut(rest, ":")
		if !found {
			return nil, formatError(r, "expecting host:port:address[:address_port]")
		}
		if host == "" {
			return nil, formatError(r, "host cannot be empty")
		}
		hostPort, err := parseResolvePort(rawHostPort)
		if err != nil {
			return nil, formatError(r, "expecting a host port from 1 to 65535")
		}
		// An IPv6 address contains colons, so it must be enclosed in brackets,
		// e.g. host:443:[::1]:5000. The ipv6 zone is not parsed.
		rawAddress, rawAddressPort, hasAddressPort := strings.Cut(rawTarget, ":")
		if rest, ok := strings.CutPrefix(rawTarget, "["); ok {
			var found bool
			rawAddress, rest, found = strings.Cut(rest, "]")
			if !found {
				return nil, formatError(r, "invalid IP address")
			}
			rawAddressPort, hasAddressPort = strings.CutPrefix(rest, ":")
			if !hasAddressPort && rest != "" {
				return nil, formatError(r, "invalid IP address")
			}
		}
		address, err := netip.ParseAddr(rawAddress)
		if err != nil || address.Zone() != "" {
			return nil, formatError(r, "invalid IP address")
		}
		addressPort := hostPort
		if hasAddressPort {
			addressPort, err = parseResolvePort(rawAddressPort)
			if err != nil {
				return nil, formatError(r, "expecting an address port from 1 to 65535")
			}
		}
		dialer.Add(host, hostPort, net.IP(address.AsSlice()), addressPort)
	}
	dialer.BaseDialContext = baseDial
	return dialer.DialContext, nil
}

// parseResolvePort parses a TCP port of a resolve flag. A port out of range
// would never match a request, or fail only when dialing.
func parseResolvePort(s string) (int, error) {
	port, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, err
	}
	if port == 0 {
		return 0, errors.New("port 0 is not allowed")
	}
	return int(port), nil
}

// normalizeCredentialHost returns the canonical registry host name used to
// scope credentials: host names are lower-cased and "docker.io" is mapped to
// "registry-1.docker.io".
func normalizeCredentialHost(registry string) string {
	return (properties.Resource{Registry: strings.ToLower(registry)}).Host()
}

func (remo *Remote) credentialStore() (credentials.Store, error) {
	if remo.store == nil {
		store, err := credential.NewStore(remo.Configs...)
		if err != nil {
			return nil, err
		}
		remo.store = store
	}
	return remo.store, nil
}

// ConfigPath returns the config path of the credential store.
func (remo *Remote) ConfigPath() (string, error) {
	store, err := remo.credentialStore()
	if err != nil {
		return "", err
	}
	if ds, ok := store.(*credentials.DynamicStore); ok {
		return ds.ConfigPath(), nil
	}
	return "", errors.New("store doesn't support getting config path")
}

func (remo *Remote) parseCustomHeaders() error {
	if len(remo.headerFlags) != 0 {
		headers := http.Header{}
		for _, h := range remo.headerFlags {
			name, value, found := strings.Cut(h, ":")
			if !found || strings.TrimSpace(name) == "" {
				// In conformance to the RFC 2616 specification
				// Reference: https://www.rfc-editor.org/rfc/rfc2616#section-4.2
				return fmt.Errorf("invalid header: %q", h)
			}
			// Add canonicalizes the name, so spellings that differ only in
			// case share one entry and keep the order the flags were given.
			// The HTTP client also looks up User-Agent by its canonical name,
			// so any other spelling would be sent next to the default one.
			headers.Add(name, value)
		}
		remo.headers = headers
	}
	return nil
}

// Credential returns a credential based on the remote options.
func (remo *Remote) Credential() credentials.Credential {
	return credential.Credential(remo.Username, remo.Secret)
}

// warningHandler returns the warning handler for registry. Handlers are cached
// per registry so that each distinct warning is logged once per registry.
func (remo *Remote) warningHandler(registry string, logger *slog.Logger) func(warning remote.Warning) {
	if remo.warned == nil {
		remo.warned = make(map[string]func(remote.Warning))
	}
	handler := remo.warned[registry]
	if handler == nil {
		handler = remote.NewWarningLogger(registry, logger)
		remo.warned[registry] = handler
	}
	return handler
}

// NewRegistry assembles a oras remote registry.
func (remo *Remote) NewRegistry(registry string, common Common, logger *slog.Logger) (*remote.Registry, error) {
	if err := repository.RejectScheme(registry); err != nil {
		return nil, err
	}
	// Bind the invocation's auth cache before a path builds a client, so that
	// clients with the same credential share it.
	remo.ensureAuthCaches(common)
	if remo.usesContainersConfig() {
		return remo.newConfiguredRegistry(registry, common, logger)
	}
	return remo.newClientBuilderRegistry(registry, common, logger)
}

// NewRepository assembles a oras remote repository.
func (remo *Remote) NewRepository(reference string, common Common, logger *slog.Logger) (*remote.Repository, error) {
	if err := repository.RejectScheme(reference); err != nil {
		return nil, err
	}
	// Bind the invocation's auth cache before a path builds a client, so that
	// clients with the same credential share it.
	remo.ensureAuthCaches(common)
	if remo.usesContainersConfig() {
		return remo.newConfiguredRepository(reference, common, logger)
	}
	return remo.newClientBuilderRepository(reference, common, logger)
}

// newClientBuilderRegistry assembles a registry with ClientBuilder when the
// containers configuration is disabled. It does not read registries.conf,
// certs.d or containers auth.json: TLS and headers come from the CLI flags
// only.
func (remo *Remote) newClientBuilderRegistry(registry string, common Common, logger *slog.Logger) (*remote.Registry, error) {
	parsed, err := remote.NewRegistry(registry)
	if err != nil {
		return nil, err
	}
	props := properties.NewRegistryFromReference(parsed.Reference)
	props.Attributes.TokenFlow = properties.TokenFlowDistribution
	// PlainHTTP is set before Build. Origin scoping reads the scheme from it,
	// and an explicit --plain-http=false still overrides the localhost default.
	// --insecure falls back to plain HTTP when the registry does not speak TLS.
	props.Transport.PlainHTTP = remo.configuredPlainHTTP(parsed.Reference.Registry, false)
	remo.applyPrimaryTransportFlags(&props.Transport)

	builder, err := remo.newClientBuilder(props, common, logger, nil)
	if err != nil {
		return nil, err
	}
	reg, err := builder.NewRegistry(props)
	if err != nil {
		return nil, err
	}
	reg.HandleWarning = remo.warningHandler(reg.Reference.Registry, logger)
	return reg, nil
}

// newClientBuilderRepository assembles a repository with ClientBuilder when
// the containers configuration is disabled. Invalid references are wrapped
// with the reference, as the containers configuration path does.
func (remo *Remote) newClientBuilderRepository(reference string, common Common, logger *slog.Logger) (*remote.Repository, error) {
	parsed, err := remote.NewRepository(reference)
	if err != nil {
		if errors.Is(err, errdef.ErrInvalidReference) {
			return nil, fmt.Errorf("%q: %w", reference, err)
		}
		return nil, err
	}
	props := properties.NewRegistryFromReference(parsed.Reference())
	// ClientBuilder defaults to OAuth2. Registries that only implement the
	// distribution-spec token flow need this set explicitly.
	props.Attributes.TokenFlow = properties.TokenFlowDistribution
	props.Transport.PlainHTTP = remo.configuredPlainHTTP(props.Reference.Registry, false)
	remo.applyPrimaryTransportFlags(&props.Transport)

	builder, err := remo.newClientBuilder(props, common, logger, nil)
	if err != nil {
		return nil, err
	}
	repo, err := builder.NewRepository(props)
	if err != nil {
		return nil, err
	}
	registry := repo.Registry.Reference.Registry
	repo.Registry.HandleWarning = remo.warningHandler(registry, logger)
	repo.SkipReferrersGC = true
	if remo.ReferrersAPI != ReferrersStateUnknown {
		repo.SetReferrersCapability(remo.ReferrersAPI == ReferrersStateSupported)
	}
	return repo, nil
}

// PlainHTTPFlag reports the --plain-http value and whether the flag was set.
func (remo *Remote) PlainHTTPFlag() (enabled, explicit bool) {
	if remo.plainHTTP == nil {
		return false, false
	}
	return remo.plainHTTP()
}

// ForcePlainHTTP selects plain HTTP for this command, as if --plain-http were set.
func (remo *Remote) ForcePlainHTTP() {
	remo.plainHTTP = func() (bool, bool) { return true, true }
}

// ForceTLS selects TLS for this command, including for localhost.
// https:// together with --plain-http is rejected by login before this runs.
func (remo *Remote) ForceTLS() {
	remo.forceTLS = true
}

// isPlainHTTP returns the plain http flag for a given registry.
func (remo *Remote) isPlainHTTP(registry string) bool {
	plainHTTP, enforced := remo.PlainHTTPFlag()
	if enforced {
		return plainHTTP
	}
	// An explicit https:// scheme overrides the localhost plain-HTTP default.
	// --insecure does not select a scheme here; configuredPlainHTTP handles its
	// fallback to plain HTTP.
	if remo.forceTLS {
		return false
	}
	if isLocalhostRegistry(registry) {
		// not specified, defaults to plain http for localhost
		return true
	}
	return plainHTTP
}

// ModifyError modifies error during cmd execution.
func (remo *Remote) ModifyError(cmd *cobra.Command, err error) (bool, error) {
	if errors.Is(err, auth.ErrBasicCredentialNotFound) {
		return true, remo.DecorateCredentialError(err)
	}
	if decorated, ok := remo.decorateKeyExchangeError(err); ok {
		return true, decorated
	}

	var errResp *errcode.ErrorResponse
	if errors.As(err, &errResp) {
		cmd.SetErrPrefix(oerrors.RegistryErrorPrefix)
		return true, &oerrors.Error{
			Err:            oerrors.ReportErrResp(errResp),
			Recommendation: oerrors.RecommendationOf(err),
		}
	}
	return false, err
}

// DecorateCredentialError decorate error with recommendation.
func (remo *Remote) DecorateCredentialError(err error) *oerrors.Error {
	configPath := " "
	if path, pathErr := remo.ConfigPath(); pathErr == nil {
		configPath += fmt.Sprintf("at %q ", path)
	}
	recommendation := fmt.Sprintf(`Please check whether the registry credential stored in the authentication file%sis correct`, configPath)
	if existing := oerrors.RecommendationOf(err); existing != "" {
		recommendation = existing
	}
	return &oerrors.Error{
		Err:            oerrors.TrimErrBasicCredentialNotFound(err),
		Recommendation: recommendation,
	}
}
