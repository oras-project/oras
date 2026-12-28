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

package scenario

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "oras.land/oras/test/e2e/internal/utils"
)

var (
	e2eCAFile   = e2eCertPath("ca.crt")
	e2eCertFile = e2eCertPath("client.crt")
	e2eKeyFile  = e2eCertPath("client.key")
)

// e2eCertPath returns the path of a test certificate file. The directory is set
// by scripts/run-local.sh. It defaults to the one the e2e Job mounts from the
// Secrets created in deploy.sh.
func e2eCertPath(name string) string {
	dir := os.Getenv("ORAS_E2E_CERT_DIR")
	if dir == "" {
		dir = "/etc/oras-e2e/certs"
	}
	return filepath.Join(dir, name)
}

var _ = Describe("TLS registry connection", func() {
	var tlsHost, mtlsHost string

	BeforeEach(func() {
		tlsHost = os.Getenv("TLS_REGISTRY_HOST")
		mtlsHost = os.Getenv("MTLS_REGISTRY_HOST")
		if tlsHost == "" || mtlsHost == "" {
			Skip("TLS_REGISTRY_HOST and MTLS_REGISTRY_HOST are not set")
		}
	})

	It("should succeed with --ca-file", func() {
		ORASWithoutPlainHTTP("repo", "ls", tlsHost, "--ca-file", e2eCAFile).Exec()
	})

	It("should fail without --ca-file", func() {
		ORASWithoutPlainHTTP("repo", "ls", tlsHost).
			ExpectFailure().
			// The rest of the message depends on the operating system.
			MatchErrKeyWords("failed to verify certificate: x509").
			Exec()
	})

	It("should succeed with --insecure and no CA", func() {
		ORASWithoutPlainHTTP("repo", "ls", tlsHost, "--insecure").Exec()
	})

	It("should succeed against mTLS with --cert-file and --key-file", func() {
		ORASWithoutPlainHTTP("repo", "ls", mtlsHost,
			"--ca-file", e2eCAFile,
			"--cert-file", e2eCertFile,
			"--key-file", e2eKeyFile).Exec()
	})

	It("should fail against mTLS without a client certificate", func() {
		// TLS 1.3 can reject the missing client certificate after the handshake,
		// so the transport error is "bad certificate" or "broken pipe".
		ORASWithoutPlainHTTP("repo", "ls", mtlsHost, "--ca-file", e2eCAFile).
			ExpectFailure().
			MatchErrKeyWords("could not list repositories", mtlsHost).
			Exec()
	})
})
