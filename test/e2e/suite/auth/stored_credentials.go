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
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"oras.land/oras/test/e2e/internal/testdata/foobar"
	. "oras.land/oras/test/e2e/internal/utils"
)

const (
	// mappedHost is a non-existent host name that can only be reached through
	// a --resolve rule.
	mappedHost = "oras.e2e.test"
	// dockerHubHost is the registry host serving docker.io references.
	dockerHubHost = "registry-1.docker.io"
	// dockerHubCredentialKey is the key under which `docker login` and
	// `oras login` save Docker Hub credentials.
	dockerHubCredentialKey = "https://index.docker.io/v1/"
)

// writeRegistryConfig writes a registry config file holding the test
// credential under each given key and returns its path.
func writeRegistryConfig(keys ...string) string {
	cred := base64.StdEncoding.EncodeToString([]byte(Username + ":" + Password))
	auths := make([]string, 0, len(keys))
	for _, key := range keys {
		auths = append(auths, fmt.Sprintf("%q:{\"auth\":%q}", key, cred))
	}
	path := filepath.Join(GinkgoT().TempDir(), "config.json")
	content := fmt.Sprintf("{\"auths\":{%s}}", strings.Join(auths, ","))
	Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
	return path
}

// resolveRule maps host on port 80 to the registry under test. The test fails
// if the registry host cannot be resolved to an IPv4 address, because
// --resolve only accepts an IP address, and IPv6 cannot be written in its
// colon-separated format.
func resolveRule(host string) string {
	regHost, port, _ := strings.Cut(Host, ":")
	addrs, err := net.LookupIP(regHost)
	Expect(err).ShouldNot(HaveOccurred(), "failed to look up registry host %q", regHost)
	var ip string
	for _, addr := range addrs {
		if v4 := addr.To4(); v4 != nil {
			ip = v4.String()
			break
		}
	}
	Expect(ip).ShouldNot(BeEmpty(), "registry host %q has no IPv4 address", regHost)
	return fmt.Sprintf("%s:80:%s:%s", host, ip, port)
}

var _ = Describe("Common registry user with stored credentials", func() {
	// Every command below omits --username and --password, so the only way to
	// authenticate is to look up the credential stored in --registry-config.
	// --plain-http is always forced, so a mapped host name that is not
	// resolved fails instead of reaching a real registry.
	resolve := func(ref, configPath, host string) *ExecOption {
		return ORAS("resolve", ref, "--registry-config", configPath, "--resolve", resolveRule(host), "--plain-http")
	}
	imageRef := func(registry string) string {
		return RegistryRef(registry, ImageRepo, foobar.Tag)
	}

	When("the registry host is mapped by --resolve", func() {
		It("should use the credential stored under the mapped host", func() {
			config := writeRegistryConfig(mappedHost)
			resolve(imageRef(mappedHost), config, mappedHost).MatchContent(foobar.Digest + "\n").Exec()
		})

		It("should use the credential stored under the mapped host for a reference with the default port", func() {
			config := writeRegistryConfig(mappedHost)
			resolve(imageRef(mappedHost+":80"), config, mappedHost).MatchContent(foobar.Digest + "\n").Exec()
		})

		It("should fail when no credential is stored for the mapped host", func() {
			config := writeRegistryConfig("other.e2e.test")
			resolve(imageRef(mappedHost), config, mappedHost).
				ExpectFailure().
				MatchErrKeyWords("Error:", "basic credential not found").
				Exec()
		})
	})

	When("the registry is Docker Hub mapped by --resolve", func() {
		It("should use the credential stored under the Docker Hub legacy key", func() {
			config := writeRegistryConfig(dockerHubCredentialKey)
			resolve(imageRef("docker.io"), config, dockerHubHost).MatchContent(foobar.Digest + "\n").Exec()
		})

		It("should use the credential stored under the Docker Hub legacy key for a registry-1.docker.io reference", func() {
			config := writeRegistryConfig(dockerHubCredentialKey)
			resolve(imageRef(dockerHubHost), config, dockerHubHost).MatchContent(foobar.Digest + "\n").Exec()
		})

		It("should fail when no Docker Hub credential is stored", func() {
			config := writeRegistryConfig("other.e2e.test")
			resolve(imageRef("docker.io"), config, dockerHubHost).
				ExpectFailure().
				MatchErrKeyWords("Error:", "basic credential not found").
				Exec()
		})
	})
})
