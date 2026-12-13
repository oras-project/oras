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

package root

import (
	"fmt"
	"strings"

	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/credential"
)

type logoutOptions struct {
	hostname string

	debug   bool
	configs []string
}

func logoutCmd() *cobra.Command {
	var opts logoutOptions
	cmd := &cobra.Command{
		Use:   "logout [flags] <registry>",
		Short: "Log out from a remote registry",
		Long:  `Log out from a remote registry`,
		Example: `  # Log out from a registry
  oras logout localhost:5000

  # Log out from a registry with a custom auth config path
  oras logout --registry-config ~/.config/oras/auth.json localhost:5000`,
		Args: oerrors.CheckArgs(argument.Exactly(1), "the registry you want to log out"),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.hostname = args[0]
			return runLogout(cmd, opts)
		},
	}

	cmd.Flags().BoolVarP(&opts.debug, "debug", "d", false, "debug mode")
	cmd.Flags().StringArrayVarP(&opts.configs, "registry-config", "", nil, "auth config path")
	return cmd
}

func runLogout(cmd *cobra.Command, opts logoutOptions) error {
	ctx := cmd.Context()
	if opts.debug {
		logrus.SetLevel(logrus.DebugLevel)
	}

	// Reject unsupported URL schemes up front so that the error names the
	// scheme instead of leaking a tag or digest parse error. Supported schemes
	// are stripped.
	if i := strings.Index(opts.hostname, "://"); i >= 0 {
		scheme := opts.hostname[:i]
		if !strings.ContainsAny(scheme, "/?#:") {
			switch scheme {
			case "oci", "http", "https":
				rest := opts.hostname[i+3:]
				// Reject a second scheme so concatenated schemes such as
				// "https://https://host" are not silently accepted.
				if j := strings.Index(rest, "://"); j >= 0 {
					if next := rest[:j]; !strings.ContainsAny(next, "/?#:") {
						return fmt.Errorf("%w: %q: multiple URL schemes are not supported", errdef.ErrInvalidReference, opts.hostname)
					}
				}
				opts.hostname = rest
			default:
				return fmt.Errorf("%w: %q: unsupported URL scheme %q", errdef.ErrInvalidReference, opts.hostname, scheme)
			}
		}
	}

	resource, err := properties.ParseResource(opts.hostname)
	if err != nil {
		return err
	}

	// Open every --registry-config so a bad fallback path still fails. Delete
	// uses only the first file. A credential that is also in a later file stays
	// usable, so logout fails instead of reporting success.
	if len(opts.configs) > 1 {
		if _, err := credential.NewStore(opts.configs...); err != nil {
			return err
		}
	}
	configs := opts.configs
	if len(configs) > 1 {
		configs = configs[:1]
	}
	store, err := credential.NewStore(configs...)
	if err != nil {
		return err
	}

	// Require the exact requested credential to exist. Get on a plain file
	// store uses exact-key matching (after normalization), so a host-level
	// lookup does not fall back to a scoped entry and vice versa. The key is
	// derived the same way as remote.Logout, including its rejection of
	// path-scoped credentials for registries that do not support them.
	key := remote.ServerAddressFromRegistry(resource.Registry)
	if resource.Path != "" {
		if key != resource.Host() {
			return fmt.Errorf("%w: registry %q does not support path-scoped credentials", errdef.ErrUnsupported, resource.Registry)
		}
		key = key + "/" + resource.Path
	}
	cred, err := store.Get(ctx, key)
	if err != nil {
		return err
	}
	if cred.IsEmpty() {
		return fmt.Errorf("not logged into %s", key)
	}
	for i := 1; i < len(opts.configs); i++ {
		path := opts.configs[i]
		fallback, err := credential.NewStore(path)
		if err != nil {
			return err
		}
		fallbackCred, err := fallback.Get(ctx, key)
		if err != nil {
			return err
		}
		if !fallbackCred.IsEmpty() {
			return fmt.Errorf("credential for %s is in fallback registry config %s, which logout does not modify", key, path)
		}
	}

	if err := remote.Logout(ctx, store, resource); err != nil {
		return err
	}
	// Same as "Login Succeeded": a printer error must not fail a logout that already deleted.
	printer := output.NewPrinter(cmd.OutOrStdout(), cmd.OutOrStderr())
	_ = printer.Println("Removed login credentials for " + key)
	return nil
}
