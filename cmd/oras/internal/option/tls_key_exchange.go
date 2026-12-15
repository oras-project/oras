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
	"net"
	"slices"
	"strings"

	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

const tlsKeyExchangeFlag = "tls-key-exchange"

// tlsKeyExchanges maps the accepted --tls-key-exchange names, which are the
// IANA TLS Supported Groups names, to Go's key exchange identifiers.
var tlsKeyExchanges = map[string]tls.CurveID{
	"x25519mlkem768":     tls.X25519MLKEM768,
	"secp256r1mlkem768":  tls.SecP256r1MLKEM768,
	"secp384r1mlkem1024": tls.SecP384r1MLKEM1024,
	"mlkem1024":          tls.MLKEM1024,
	"x25519":             tls.X25519,
	"secp256r1":          tls.CurveP256,
	"secp384r1":          tls.CurveP384,
	"secp521r1":          tls.CurveP521,
}

// parseTLSKeyExchanges turns the --tls-key-exchange values into curve
// preferences; Go decides the order among them. An empty list returns nil,
// which keeps Go's defaults (hybrid post-quantum first, classical fallback).
func parseTLSKeyExchanges(names []string) ([]tls.CurveID, error) {
	var curves []tls.CurveID
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			// "mlkem1024," leaves an empty entry after the trailing comma.
			continue
		}
		id, ok := tlsKeyExchanges[strings.ToLower(name)]
		if !ok {
			supported := make([]string, 0, len(tlsKeyExchanges))
			for k := range tlsKeyExchanges {
				supported = append(supported, k)
			}
			slices.Sort(supported)
			return nil, fmt.Errorf("unsupported TLS key exchange %q, supported: %s", name, strings.Join(supported, ", "))
		}
		if !slices.Contains(curves, id) {
			curves = append(curves, id)
		}
	}
	return curves, nil
}

// parseKeyExchanges parses the --tls-key-exchange flag once and keeps the
// result for tlsConfig and applyPrimaryTransportFlags.
func (remo *Remote) parseKeyExchanges() error {
	curves, err := parseTLSKeyExchanges(remo.KeyExchanges)
	if err != nil {
		return err
	}
	remo.keyExchanges = curves
	return nil
}

// decorateKeyExchangeError adds a recommendation to a TLS handshake failure
// when --tls-key-exchange restricted the key exchanges offered.
func (remo *Remote) decorateKeyExchangeError(err error) (*oerrors.Error, bool) {
	if len(remo.keyExchanges) == 0 {
		return nil, false
	}
	// A server that shares no key exchange with the client sends the
	// handshake_failure alert, which crypto/tls reports as a "remote error".
	var opErr *net.OpError
	if !errors.As(err, &opErr) || opErr.Op != "remote error" || opErr.Err == nil || opErr.Err.Error() != "tls: handshake failure" {
		return nil, false
	}
	return &oerrors.Error{
		Err:            err,
		Recommendation: fmt.Sprintf("The registry may not support the TLS key exchanges set with --%s (%s). Remove the flag or add a key exchange the registry supports, such as x25519mlkem768 or x25519", remo.flagPrefix+tlsKeyExchangeFlag, strings.Join(remo.KeyExchanges, ",")),
	}, true
}
