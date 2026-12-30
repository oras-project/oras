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
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/credential"
	orasio "oras.land/oras/internal/io"
)

type loginOptions struct {
	option.Common
	option.Remote
	Hostname string
}

func loginCmd() *cobra.Command {
	var opts loginOptions
	cmd := &cobra.Command{
		Use:   "login [flags] <registry>[/<repository>]",
		Short: "Log in to a remote registry or repository",
		Long: `Log in to a remote registry or repository

Credentials are checked against the registry host and stored for the registry, namespace, or repository given on the command line.`,
		Example: `  # Log in with username and password from command line flags
  oras login -u username -p password localhost:5000

  # Log in to a namespace or repository
  oras login -u username -p password localhost:5000/team

  # Log in to a plain HTTP registry given as a URL
  oras login -u username -p password http://localhost:5000

  # Log in with username and password from stdin
  oras login -u username --password-stdin localhost:5000

  # Log in with identity token from command line flags
  oras login --identity-token token localhost:5000

  # Log in with identity token from stdin
  oras login --identity-token-stdin localhost:5000

  # Log in with username and password in an interactive terminal
  oras login localhost:5000

  # Log in with username and password in an interactive terminal and no TLS check
  oras login --insecure localhost:5000`,
		Args: oerrors.CheckArgs(argument.Exactly(1), "the registry or repository to log in to"),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			return option.Parse(cmd, &opts)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Hostname = args[0]
			return runLogin(cmd, opts)
		},
	}
	option.AddDeprecatedVerboseFlag(cmd.Flags())
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Remote)
}

func runLogin(cmd *cobra.Command, opts loginOptions) (err error) {
	ctx, logger := command.GetLogger(cmd, &opts.Common)

	// Validate the target the same way logout does, before asking for a
	// credential. A URL scheme is not part of the credential key: http://
	// selects plain HTTP, https:// selects TLS, and oci:// is ignored. The client
	// connects to the registry host only; a namespace or repository becomes
	// the credential key. Tags and digests are rejected, and docker.io has no
	// path-scoped credential key.
	if err := applyLoginScheme(&opts); err != nil {
		return err
	}
	resource, err := properties.ParseResource(opts.Hostname)
	if err != nil {
		return err
	}
	if err := validateLoginResource(resource); err != nil {
		return err
	}

	// A credential read from stdin has consumed all of stdin, so prompting for
	// it again would only read nothing.
	if opts.Secret == "" && opts.SecretFromStdin() {
		if cmd.Flags().Changed("identity-token-stdin") {
			return errors.New("the identity token read from stdin is empty")
		}
		return errors.New("the password read from stdin is empty")
	}

	// prompt for credential
	if opts.Secret == "" {
		if opts.Username == "" {
			// prompt for username
			username, err := readLine(ctx, cmd.InOrStdin(), opts.Printer, "Username: ", false)
			if err != nil {
				return err
			}
			opts.Username = strings.TrimSpace(username)
		}
		if opts.Username == "" {
			// prompt for token
			if opts.Secret, err = readLine(ctx, cmd.InOrStdin(), opts.Printer, "Token: ", true); err != nil {
				return err
			} else if opts.Secret == "" {
				return errors.New("token required")
			}
		} else {
			// prompt for password
			if opts.Secret, err = readLine(ctx, cmd.InOrStdin(), opts.Printer, "Password: ", true); err != nil {
				return err
			} else if opts.Secret == "" {
				return errors.New("password required")
			}
		}
	}

	store, err := credential.NewStore(opts.Configs...)
	if err != nil {
		return err
	}
	reg, err := opts.NewRegistry(resource.Registry, opts.Common, logger)
	if err != nil {
		return err
	}
	reg.Reference.Repository = resource.Path
	if err = remote.Login(ctx, store, reg, opts.Credential()); err != nil {
		return err
	}
	_ = opts.Printer.Println("Login Succeeded")
	return nil
}

// applyLoginScheme reads a URL scheme before ParseResource strips it.
// http:// selects plain HTTP. https:// selects TLS, including for localhost.
// oci:// is ignored. An explicit --plain-http flag that disagrees with
// http:// or https:// is an error.
func applyLoginScheme(opts *loginOptions) error {
	enabled, explicit := opts.PlainHTTPFlag()
	switch loginScheme(opts.Hostname) {
	case "http":
		if explicit && !enabled {
			return oerrors.Usage(fmt.Errorf("%w: http:// conflicts with --plain-http=false", errdef.ErrInvalidReference))
		}
		opts.ForcePlainHTTP()
	case "https":
		if explicit && enabled {
			return oerrors.Usage(fmt.Errorf("%w: https:// conflicts with --plain-http", errdef.ErrInvalidReference))
		}
		opts.ForceTLS()
	}
	return nil
}

func loginScheme(raw string) string {
	// URL schemes are case-insensitive
	scheme, _, ok := strings.Cut(raw, "://")
	if !ok {
		return ""
	}
	switch strings.ToLower(scheme) {
	case "https":
		return "https"
	case "http":
		return "http"
	case "oci":
		return "oci"
	default:
		return ""
	}
}

// validateLoginResource rejects a scope whose credential key the store could
// not address. remote.Login enforces the same rule when it stores the credential.
func validateLoginResource(resource properties.Resource) error {
	if resource.Path == "" {
		return nil
	}
	if remote.ServerAddressFromRegistry(resource.Registry) != resource.Host() {
		return fmt.Errorf("%w: registry %q does not support path-scoped credentials", errdef.ErrUnsupported, resource.Registry)
	}
	return nil
}

func readLine(ctx context.Context, in io.Reader, outWriter io.Writer, prompt string, silent bool) (string, error) {
	_, _ = fmt.Fprint(outWriter, prompt)
	var bytes []byte
	var err error
	if f, ok := in.(*os.File); silent && ok && term.IsTerminal(int(f.Fd())) {
		fd := int(f.Fd())
		state, stateErr := term.GetState(fd)
		if stateErr != nil {
			return "", stateErr
		}
		type result struct {
			bytes []byte
			err   error
		}
		done := make(chan result, 1)
		go func() {
			b, err := term.ReadPassword(fd)
			done <- result{bytes: b, err: err}
		}()
		select {
		case <-ctx.Done():
			// ReadPassword restores echo in a defer that never runs on this path.
			_ = term.Restore(fd, state)
			return "", ctx.Err()
		case r := <-done:
			bytes, err = r.bytes, r.err
		}
		if err == nil {
			_, err = fmt.Fprintln(outWriter)
		}
	} else {
		bytes, err = orasio.ReadLineContext(ctx, in)
	}
	if err != nil {
		return "", err
	}
	return string(bytes), nil
}
