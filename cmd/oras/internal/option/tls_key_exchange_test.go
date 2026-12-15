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
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

// negotiate runs a TLS handshake from the remote's TLS config against a test
// server that accepts serverCurves (nil: Go's defaults) and returns the
// negotiated key exchange.
func negotiate(t *testing.T, remo *Remote, serverCurves []tls.CurveID) (tls.CurveID, error) {
	t.Helper()
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = &tls.Config{CurvePreferences: serverCurves}
	ts.StartTLS()
	defer ts.Close()

	if err := remo.parseKeyExchanges(); err != nil {
		t.Fatalf("parseKeyExchanges() error = %v", err)
	}
	config, err := remo.tlsConfig(nil)
	if err != nil {
		t.Fatalf("tlsConfig() error = %v", err)
	}
	config.InsecureSkipVerify = true //nolint:gosec // test server certificate
	dialer := &tls.Dialer{Config: config}
	conn, err := dialer.DialContext(context.Background(), "tcp", ts.Listener.Addr().String())
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState().CurveID, nil
}

func TestRemote_tlsKeyExchange_default(t *testing.T) {
	// Without the flag, Go's defaults apply: hybrid post-quantum first.
	got, err := negotiate(t, &Remote{}, nil)
	if err != nil {
		t.Fatalf("handshake error = %v", err)
	}
	if got != tls.X25519MLKEM768 {
		t.Errorf("negotiated %v, want %v", got, tls.X25519MLKEM768)
	}
	// Classical-only registries still work.
	got, err = negotiate(t, &Remote{}, []tls.CurveID{tls.CurveP256})
	if err != nil {
		t.Fatalf("handshake with classical-only server error = %v", err)
	}
	if got != tls.CurveP256 {
		t.Errorf("negotiated %v, want %v", got, tls.CurveP256)
	}
	// Go's defaults do not offer pure ML-KEM-1024.
	if _, err := negotiate(t, &Remote{}, []tls.CurveID{tls.MLKEM1024}); err == nil {
		t.Error("handshake with an MLKEM1024-only server succeeded without --tls-key-exchange")
	}
}

func TestRemote_tlsKeyExchange_cnsa2(t *testing.T) {
	remo := &Remote{KeyExchanges: []string{"mlkem1024", "SecP384r1MLKEM1024"}}
	got, err := negotiate(t, remo, []tls.CurveID{tls.MLKEM1024})
	if err != nil {
		t.Fatalf("handshake error = %v", err)
	}
	if got != tls.MLKEM1024 {
		t.Errorf("negotiated %v, want %v", got, tls.MLKEM1024)
	}
	// A post-quantum-only setting refuses classical key exchange.
	if _, err := negotiate(t, remo, []tls.CurveID{tls.X25519, tls.CurveP256}); err == nil {
		t.Error("handshake with a classical-only server succeeded")
	}
}

func Test_parseTLSKeyExchanges(t *testing.T) {
	got, err := parseTLSKeyExchanges([]string{"MLKEM1024", " x25519 ", "mlkem1024"})
	if err != nil {
		t.Fatalf("parseTLSKeyExchanges() error = %v", err)
	}
	if want := []tls.CurveID{tls.MLKEM1024, tls.X25519}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("parseTLSKeyExchanges() = %v, want %v", got, want)
	}
	if got, err := parseTLSKeyExchanges(nil); err != nil || got != nil {
		t.Errorf("parseTLSKeyExchanges(nil) = %v, %v; want nil, nil", got, err)
	}
	if _, err := parseTLSKeyExchanges([]string{"kyber768"}); err == nil {
		t.Error("parseTLSKeyExchanges(kyber768) succeeded, want error")
	}
}

func TestRemote_tlsConfig_transportKeyExchanges(t *testing.T) {
	transport := &properties.Transport{CurvePreferences: []tls.CurveID{tls.MLKEM1024}}

	config, err := (&Remote{}).tlsConfig(transport)
	if err != nil {
		t.Fatalf("tlsConfig() error = %v", err)
	}
	if !slices.Equal(config.CurvePreferences, []tls.CurveID{tls.MLKEM1024}) {
		t.Errorf("CurvePreferences = %v, want the registry configuration's [MLKEM1024]", config.CurvePreferences)
	}

	remo := &Remote{KeyExchanges: []string{"secp384r1mlkem1024"}}
	if err := remo.parseKeyExchanges(); err != nil {
		t.Fatalf("parseKeyExchanges() error = %v", err)
	}
	config, err = remo.tlsConfig(transport)
	if err != nil {
		t.Fatalf("tlsConfig() error = %v", err)
	}
	if !slices.Equal(config.CurvePreferences, []tls.CurveID{tls.SecP384r1MLKEM1024}) {
		t.Errorf("CurvePreferences = %v, want the flag's [SecP384r1MLKEM1024]", config.CurvePreferences)
	}
}

// newKeyExchangeServer serves characterizationBlob over TLS and accepts only
// the given key exchanges.
func newKeyExchangeServer(t *testing.T, curves []tls.CurveID) *httptest.Server {
	t.Helper()
	blobPath := "/v2/repo/blobs/" + digest.FromBytes(characterizationBlob).String()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == blobPath {
			_, _ = w.Write(characterizationBlob)
			return
		}
		http.NotFound(w, r)
	}))
	server.TLS = loadTestingTLSConfig()
	server.TLS.CurvePreferences = curves
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func fetchBlobError(opts *Remote, reference string) error {
	repo, err := opts.NewRepository(reference, Common{}, logrus.New())
	if err != nil {
		return err
	}
	rc, err := repo.Fetch(context.Background(), characterizationBlobDescriptor())
	if err != nil {
		return err
	}
	return rc.Close()
}

func TestRemote_tlsKeyExchange_experimentalClients(t *testing.T) {
	for _, mode := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"containers configuration", func(t *testing.T) {
			t.Helper()
			useContainersConfig(t, "")
		}},
		{"client builder", useClientBuilder},
	} {
		t.Run(mode.name, func(t *testing.T) {
			mode.setup(t)
			host := serverHost(t, newKeyExchangeServer(t, []tls.CurveID{tls.MLKEM1024}))

			// Go's defaults do not offer pure ML-KEM-1024, so the
			// handshake fails without the flag.
			opts := Remote{Insecure: true, plainHTTP: plainHTTPNotSpecified}
			if err := fetchBlobError(&opts, host+"/repo"); err == nil {
				t.Fatal("Fetch() succeeded without --tls-key-exchange, want a handshake failure")
			}

			// The flag reaches the client's transport.
			opts = Remote{Insecure: true, KeyExchanges: []string{"mlkem1024"}, plainHTTP: plainHTTPNotSpecified}
			if err := opts.parseKeyExchanges(); err != nil {
				t.Fatalf("parseKeyExchanges() error = %v", err)
			}
			fetchCharacterizationBlob(t, &opts, host+"/repo")
		})
	}
}

func TestApplyPrimaryTransportFlags_keyExchanges(t *testing.T) {
	// No --header flag, so applyPrimaryTransportFlags returns early after
	// the TLS settings.
	opts := Remote{KeyExchanges: []string{"secp384r1mlkem1024"}}
	if err := opts.parseKeyExchanges(); err != nil {
		t.Fatalf("parseKeyExchanges() error = %v", err)
	}
	transport := &properties.Transport{CurvePreferences: []tls.CurveID{tls.X25519}}
	opts.applyPrimaryTransportFlags(transport)
	if want := []tls.CurveID{tls.SecP384r1MLKEM1024}; !slices.Equal(transport.CurvePreferences, want) {
		t.Errorf("CurvePreferences = %v, want the flag's %v", transport.CurvePreferences, want)
	}

	// Without the flag, the registry configuration's value is kept.
	transport = &properties.Transport{CurvePreferences: []tls.CurveID{tls.MLKEM1024}}
	(&Remote{}).applyPrimaryTransportFlags(transport)
	if want := []tls.CurveID{tls.MLKEM1024}; !slices.Equal(transport.CurvePreferences, want) {
		t.Errorf("CurvePreferences = %v, want %v kept", transport.CurvePreferences, want)
	}
}

func Test_parseTLSKeyExchanges_emptyEntries(t *testing.T) {
	got, err := parseTLSKeyExchanges([]string{"mlkem1024", "", " "})
	if err != nil {
		t.Fatalf("parseTLSKeyExchanges() error = %v", err)
	}
	if want := []tls.CurveID{tls.MLKEM1024}; !slices.Equal(got, want) {
		t.Errorf("parseTLSKeyExchanges() = %v, want %v", got, want)
	}
}

func TestRemote_ModifyError_keyExchangeHandshakeFailure(t *testing.T) {
	host := serverHost(t, newKeyExchangeServer(t, []tls.CurveID{tls.X25519}))
	opts := Remote{Insecure: true, KeyExchanges: []string{"mlkem1024"}, plainHTTP: plainHTTPNotSpecified}
	if err := opts.parseKeyExchanges(); err != nil {
		t.Fatalf("parseKeyExchanges() error = %v", err)
	}
	fetchErr := fetchBlobError(&opts, host+"/repo")
	if fetchErr == nil {
		t.Fatal("Fetch() succeeded, want a handshake failure")
	}

	cmd := &cobra.Command{}
	modified, err := opts.ModifyError(cmd, fetchErr)
	if !modified {
		t.Fatalf("ModifyError() modified = false, error = %v", fetchErr)
	}
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "--tls-key-exchange (mlkem1024)") {
		t.Errorf("ModifyError() = %#v, want a recommendation naming --tls-key-exchange", err)
	}
	if !errors.Is(err, fetchErr) {
		t.Error("ModifyError() dropped the original error")
	}

	target := Target{Remote: opts}
	if modified, _ := target.ModifyError(cmd, fetchErr); !modified {
		t.Error("Target.ModifyError() modified = false, want the recommendation")
	}

	// Without the flag, a handshake failure is left unchanged.
	if modified, _ := (&Remote{}).ModifyError(cmd, fetchErr); modified {
		t.Error("ModifyError() modified the error without --tls-key-exchange")
	}
}

func TestRemote_Parse_tlsKeyExchangeFlag(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		args   []string
		want   []tls.CurveID
	}{
		{name: "flag with trailing empty entry", args: []string{"--tls-key-exchange=mlkem1024,"}, want: []tls.CurveID{tls.MLKEM1024}},
		{name: "prefixed flag", prefix: "from-", args: []string{"--from-tls-key-exchange", "secp384r1mlkem1024,mlkem1024"}, want: []tls.CurveID{tls.SecP384r1MLKEM1024, tls.MLKEM1024}},
		{name: "no flag", args: nil, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			var remo Remote
			remo.ApplyFlagsWithPrefix(cmd.Flags(), tt.prefix, "")
			if err := cmd.Flags().Parse(tt.args); err != nil {
				t.Fatalf("parsing flags: %v", err)
			}
			if err := remo.Parse(cmd); err != nil {
				t.Fatalf("Remote.Parse() error = %v", err)
			}
			config, err := remo.tlsConfig(nil)
			if err != nil {
				t.Fatalf("tlsConfig() error = %v", err)
			}
			if !slices.Equal(config.CurvePreferences, tt.want) {
				t.Fatalf("CurvePreferences = %v, want %v", config.CurvePreferences, tt.want)
			}
		})
	}
}
