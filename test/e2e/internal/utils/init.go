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

package utils

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"
	"github.com/oras-project/oras-go/v3/registry"
)

// ORASPath points to the to-be-tested oras binary.
var ORASPath string

// Host points to the registry service where E2E specs will be run against.
var Host string

// FallbackHost points to the registry service where fallback E2E specs will be run against.
var FallbackHost string

// ZOTHost points to the zot service where E2E specs will be run against.
var ZOTHost string

// e2eContainersHome is a per-process home used only by backup and restore, so
// those commands do not read the machine's registries.conf, policy.json, or
// certs.d. Credentials are written into that home as a plain Docker config,
// because a credential helper such as Docker Desktop cannot read the store
// after HOME changes.
var e2eContainersHome string

func init() {
	Host = os.Getenv(RegHostKey)
	if Host == "" {
		Host = "localhost:5000"
		fmt.Fprintf(os.Stderr, "cannot find host name in %s, using %s instead\n", RegHostKey, Host)
	}
	ref := registry.Reference{
		Registry: Host,
	}
	if err := ref.ValidateRegistry(); err != nil {
		panic(err)
	}

	FallbackHost = os.Getenv(FallbackRegHostKey)
	if FallbackHost == "" {
		FallbackHost = "localhost:6000"
		fmt.Fprintf(os.Stderr, "cannot find fallback host name in %s, using %s instead\n", FallbackRegHostKey, FallbackHost)
	}
	ref.Registry = FallbackHost
	if err := ref.ValidateRegistry(); err != nil {
		panic(err)
	}

	ZOTHost = os.Getenv(ZOTHostKey)
	if ZOTHost == "" {
		ZOTHost = "localhost:7000"
		fmt.Fprintf(os.Stderr, "cannot find zot host name in %s, using %s instead\n", ZOTHostKey, ZOTHost)
	}
	ref.Registry = ZOTHost
	if err := ref.ValidateRegistry(); err != nil {
		panic(err)
	}

	// setup test data
	pwd, err := os.Getwd()
	if err != nil {
		panic(err)
	}

	// to simplify debugging via `go test`, TestDataRoot cannot be passed via ginkgo argument or env var
	TestDataRoot = filepath.Join(pwd, "..", "..", "testdata")
	if fi, err := os.Stat(TestDataRoot); err != nil || !fi.IsDir() {
		panic(fmt.Errorf("failed to find test data in %q", TestDataRoot))
	}
	BeforeSuite(func() {
		ORASPath = os.Getenv("ORAS_PATH")
		var covDumpPath string
		if covDumpPath = os.Getenv("GOCOVERDIR"); covDumpPath != "" {
			fmt.Printf("Coverage file dump path: %q\n", covDumpPath)
			if ORASPath != "" {
				fmt.Printf("Pre-built oras in %q will be ignored\n", ORASPath)
				ORASPath = ""
			}

			// confirm the existence of dump folder
			err := os.MkdirAll(covDumpPath, 0700)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
		}

		if filepath.IsAbs(ORASPath) {
			fmt.Printf("Testing based on pre-built binary located in %q\n", ORASPath)
		} else if workspacePath := os.Getenv("GITHUB_WORKSPACE"); ORASPath != "" && workspacePath != "" {
			// add workspacePath as prefix, both path env should not be empty
			ORASPath = filepath.Join(workspacePath, ORASPath)
			ORASPath, err = filepath.Abs(ORASPath)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			fmt.Printf("Testing based on pre-built binary located in %q\n", ORASPath)
		} else {
			// fallback to native build to facilitate local debugging
			buildArgs := []string{}
			if covDumpPath != "" {
				fmt.Printf("coverage instrumenting is enabled\n")
				buildArgs = append(buildArgs, "-coverpkg", "oras.land/oras/cmd/oras/...,oras.land/oras/internal/...")
			}
			ORASPath, err = gexec.Build("oras.land/oras/cmd/oras", buildArgs...)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			DeferCleanup(gexec.CleanupBuildArtifacts)
			fmt.Printf("Testing based on temp binary located in %q\n", ORASPath)
		}

		// Login
		cmd := exec.Command(ORASPath, "login", Host, "-u", Username, "-p", Password, "--plain-http")
		output, err := cmd.CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Login to %s failed:\n%s\n", Host, string(output))
		}
		gomega.Expect(err).ShouldNot(gomega.HaveOccurred())

		cmd = exec.Command(ORASPath, "login", FallbackHost, "-u", Username, "-p", Password, "--plain-http")
		output, err = cmd.CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Login to %s failed:\n%s\n", FallbackHost, string(output))
		}
		gomega.Expect(err).ShouldNot(gomega.HaveOccurred())

		cmd = exec.Command(ORASPath, "login", ZOTHost, "-u", Username, "-p", Password, "--plain-http")
		output, err = cmd.CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Login to %s failed:\n%s\n", ZOTHost, string(output))
		}
		gomega.Expect(err).ShouldNot(gomega.HaveOccurred())

		setupE2EContainersHome()
		writeE2EDockerAuth(Host, Username, Password)
		writeE2EDockerAuth(FallbackHost, Username, Password)
		writeE2EDockerAuth(ZOTHost, Username, Password)
		// backup and restore no longer take --plain-http. Localhost is still
		// detected automatically; other HTTP hosts need registries.conf.
		if os.Getenv("ORAS_E2E_PLAIN_HTTP") == "true" {
			WriteE2ERegistriesDropIn("oras-e2e-plain-http.conf", E2ERegistryDropIn(Host)+E2ERegistryDropIn(FallbackHost)+E2ERegistryDropIn(ZOTHost))
		}
	})
}

func setupE2EContainersHome() {
	home, err := os.MkdirTemp("", fmt.Sprintf("oras-e2e-containers-%d-", GinkgoParallelProcess()))
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	e2eContainersHome = home
	DeferCleanup(func() {
		_ = os.RemoveAll(home)
	})

	// User policy.json is read before the system file, so this keeps a
	// machine policy from refusing backup and restore.
	policyDir := filepath.Join(home, ".config", "containers")
	gomega.Expect(os.MkdirAll(policyDir, 0o700)).To(gomega.Succeed())
	gomega.Expect(os.WriteFile(filepath.Join(policyDir, "policy.json"), []byte(`{"default":[{"type":"insecureAcceptAnything"}]}`), 0o600)).To(gomega.Succeed())
}

// BackupRestoreEnv returns the environment for backup and restore: an isolated
// containers home with its own Docker config.
func BackupRestoreEnv() []string {
	env := os.Environ()
	env = append(env,
		"HOME="+e2eContainersHome,
		"DOCKER_CONFIG="+filepath.Join(e2eContainersHome, ".docker"),
		"XDG_CONFIG_HOME="+filepath.Join(e2eContainersHome, ".config"),
	)
	return env
}

// writeE2EDockerAuth stores a registry credential in the isolated backup/restore
// Docker config. The suite login still uses the real config for other commands.
func writeE2EDockerAuth(registry, username, password string) {
	if e2eContainersHome == "" || registry == "" || username == "" {
		return
	}
	dir := filepath.Join(e2eContainersHome, ".docker")
	gomega.Expect(os.MkdirAll(dir, 0o700)).To(gomega.Succeed())
	path := filepath.Join(dir, "config.json")

	cfg := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		gomega.Expect(json.Unmarshal(data, &cfg)).To(gomega.Succeed())
	} else {
		gomega.Expect(os.IsNotExist(err)).To(gomega.BeTrue())
	}
	auths, _ := cfg["auths"].(map[string]any)
	if auths == nil {
		auths = map[string]any{}
	}
	auths[registry] = map[string]string{
		"auth": base64.StdEncoding.EncodeToString([]byte(username + ":" + password)),
	}
	cfg["auths"] = auths
	data, err := json.Marshal(cfg)
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	gomega.Expect(os.WriteFile(path, data, 0o600)).To(gomega.Succeed())
}

// rememberE2ELogin copies a successful e2e login into the isolated backup/restore
// Docker config, so a later backup can use a host that was not logged in during setup.
func rememberE2ELogin(args []string) {
	if e2eContainersHome == "" || len(args) < 2 || args[0] != "login" {
		return
	}
	registry := ""
	username := Username
	password := Password
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "-u", "--username":
			if i+1 < len(args) {
				username = args[i+1]
				i++
			}
		case "-p", "--password":
			if i+1 < len(args) {
				password = args[i+1]
				i++
			}
		default:
			if registry == "" && !strings.HasPrefix(args[i], "-") {
				registry = args[i]
			}
		}
	}
	writeE2EDockerAuth(registry, username, password)
}

// E2ERegistryDropIn returns a registries.conf entry for host. When the suite
// talks HTTP to a non-localhost registry, the entry also sets insecure = true.
// Later drop-ins replace the whole entry, so every file that names the host
// must repeat that setting.
func E2ERegistryDropIn(host string, fields ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[[registry]]\nlocation = %q\n", host)
	if os.Getenv("ORAS_E2E_PLAIN_HTTP") == "true" {
		b.WriteString("insecure = true\n")
	}
	for _, field := range fields {
		b.WriteString(field)
		if !strings.HasSuffix(field, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')
	return b.String()
}

// WriteE2ERegistriesDropIn writes a registries.conf drop-in into the isolated
// backup/restore home and removes it afterwards.
func WriteE2ERegistriesDropIn(name, content string) {
	gomega.Expect(e2eContainersHome).NotTo(gomega.BeEmpty())
	dir := filepath.Join(e2eContainersHome, ".config", "containers", "registries.conf.d")
	gomega.Expect(os.MkdirAll(dir, 0o700)).To(gomega.Succeed())
	path := filepath.Join(dir, name)
	gomega.Expect(os.WriteFile(path, []byte(content), 0o600)).To(gomega.Succeed())
	DeferCleanup(func() {
		_ = os.Remove(path)
	})
}
