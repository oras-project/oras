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
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/oras-project/oras-go/v3/registry/remote/properties"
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

	config, err := remo.tlsConfig(nil)
	if err != nil {
		t.Fatalf("tlsConfig() error = %v", err)
	}
	config.InsecureSkipVerify = true //nolint:gosec // test server certificate
	conn, err := tls.Dial("tcp", ts.Listener.Addr().String(), config)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	return conn.ConnectionState().CurveID, nil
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
	config, err = remo.tlsConfig(transport)
	if err != nil {
		t.Fatalf("tlsConfig() error = %v", err)
	}
	if !slices.Equal(config.CurvePreferences, []tls.CurveID{tls.SecP384r1MLKEM1024}) {
		t.Errorf("CurvePreferences = %v, want the flag's [SecP384r1MLKEM1024]", config.CurvePreferences)
	}
}
