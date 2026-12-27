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
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "oras.land/oras/test/e2e/internal/utils"
)

const (
	// fallbackWarning is printed when --insecure falls back to plain HTTP.
	fallbackWarning = "does not support HTTPS; using plain HTTP because --insecure is set"
	// credentialRefusal is the error for credentials over a downgraded connection.
	credentialRefusal = "refusing to send credentials"
	// httpsToHTTPError is the transport error when HTTPS reaches an HTTP server.
	httpsToHTTPError = "HTTP response to HTTPS client"
)

// resolveRuleWithPort maps host on port to the registry under test.
func resolveRuleWithPort(host, port string) string {
	rule := resolveRule(host)
	return strings.Replace(rule, host+":80:", host+":"+port+":", 1)
}

var _ = Describe("Registry that does not support HTTPS", func() {
	var emptyConfig string

	BeforeEach(func() {
		// In-cluster registries serve plain HTTP on a host name that is not
		// localhost, so only --insecure can select HTTP for them. Localhost
		// already defaults to plain HTTP and would not exercise the fallback.
		regHost, _, _ := strings.Cut(Host, ":")
		if os.Getenv("ORAS_E2E_PLAIN_HTTP") != "true" || regHost == "localhost" || net.ParseIP(regHost).IsLoopback() {
			Skip("needs a plain HTTP registry on a host name other than localhost")
		}
		emptyConfig = filepath.Join(GinkgoT().TempDir(), "empty.config.json")
	})

	When("--insecure is the only flag", func() {
		It("should fall back to plain HTTP for repo ls", func() {
			// The registry asks for credentials, so the anonymous request
			// reaching it over HTTP shows up as a missing credential.
			ORASWithoutPlainHTTP("repo", "ls", Host, "--insecure", "--registry-config", emptyConfig).
				ExpectFailure().
				MatchErrKeyWords(fallbackWarning, "basic credential not found").
				Exec()
		})

		It("should fall back to plain HTTP for a host:port mapped by --resolve", func() {
			const port = "5555"
			ORASWithoutPlainHTTP("repo", "ls", fmt.Sprintf("%s:%s", mappedHost, port), "--insecure",
				"--resolve", resolveRuleWithPort(mappedHost, port), "--registry-config", emptyConfig).
				ExpectFailure().
				MatchErrKeyWords(fallbackWarning, "basic credential not found").
				Exec()
		})

		It("should refuse stored credentials after the fallback", func() {
			config := writeRegistryConfig(Host)
			ORASWithoutPlainHTTP("repo", "ls", Host, "--insecure", "--registry-config", config).
				ExpectFailure().
				MatchErrKeyWords(fallbackWarning, credentialRefusal, "--plain-http").
				Exec()
		})

		It("should refuse to log in after the fallback", func() {
			ORASWithoutPlainHTTP("login", Host, "-u", Username, "-p", Password, "--insecure", "--registry-config", emptyConfig).
				ExpectFailure().
				MatchErrKeyWords(fallbackWarning, credentialRefusal, "--plain-http").
				Exec()
		})
	})

	When("plain HTTP is chosen explicitly", func() {
		It("should log in with --insecure and --plain-http", func() {
			ORASWithoutPlainHTTP("login", Host, "-u", Username, "-p", Password, "--insecure", "--plain-http", "--registry-config", emptyConfig).
				MatchKeyWords("Login Succeeded").
				Exec()
		})
	})

	When("HTTPS is chosen explicitly", func() {
		It("should stay on HTTPS with --plain-http=false", func() {
			ORASWithoutPlainHTTP("repo", "ls", Host, "--insecure", "--plain-http=false", "--registry-config", emptyConfig).
				ExpectFailure().
				MatchErrKeyWords(httpsToHTTPError).
				Exec()
		})

		It("should stay on HTTPS for an https:// login", func() {
			ORASWithoutPlainHTTP("login", "https://"+Host, "-u", Username, "-p", Password, "--insecure", "--registry-config", emptyConfig).
				ExpectFailure().
				MatchErrKeyWords(httpsToHTTPError).
				Exec()
		})
	})
})
