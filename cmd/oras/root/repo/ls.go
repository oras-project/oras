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

package repo

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/repository"
)

var errLimitReached = errors.New("limit reached")

type repositoryOptions struct {
	option.Remote
	option.Common
	option.Format
	hostname  string
	namespace string
	last      string
	layout    string
	limit     int
}

func emitRepositories(repos []string, namespace string, handler metadata.RepoListHandler) error {
	for _, repo := range repos {
		if namespace == "" || strings.HasPrefix(repo, namespace) {
			// list repositories under the specified namespace
			if err := handler.OnRepositoryListed(repo); err != nil {
				return err
			}
		}
	}
	return nil
}

// scopeLast returns last as a full repository name. The text output lists the
// repositories under a namespace without the namespace prefix, so a last value
// in that form is resolved under the namespace. A full repository name, as
// listed in the JSON output, is returned unchanged.
func scopeLast(last, namespace string) string {
	if last == "" || namespace == "" || strings.HasPrefix(last, namespace) {
		return last
	}
	return namespace + last
}

func listCmd() *cobra.Command {
	var opts repositoryOptions
	cmd := &cobra.Command{
		Use:   "ls [flags] <registry>",
		Short: "List the repositories under the registry",
		Long:  `List the repositories under the registry`,
		Example: `  # List the repositories under the registry
  oras repo ls localhost:5000

  # List the repositories under a namespace in the registry
  oras repo ls localhost:5000/example-namespace

  # [Experimental] List the repositories in the OCI image layout folder 'layout-dir'
  oras repo ls --oci-layout-path layout-dir

  # [Experimental] List the repositories of a registry in the OCI image layout folder 'layout-dir'
  oras repo ls --oci-layout-path layout-dir localhost:5000

  # List the repositories under the registry that include values lexically after last
  oras repo ls --last "last_repo" localhost:5000

  # [Experimental] List the repositories under the registry in JSON format
  oras repo ls localhost:5000 --format json

  # [Experimental] List the repositories under the registry using the given Go template
  oras repo ls localhost:5000 --format go-template --template "{{.repositories}}"`,
		Args: func(cmd *cobra.Command, args []string) error {
			if opts.layout != "" {
				return oerrors.CheckArgs(argument.AtMost(1), "the registry to list repositories from")(cmd, args)
			}
			return oerrors.CheckArgs(argument.Exactly(1), "the target registry to list repositories from")(cmd, args)
		},
		Aliases: []string{"list"},
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if opts.limit < 0 {
				return oerrors.Usage(fmt.Errorf("invalid limit %d: must be non-negative", opts.limit))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				var err error
				if opts.hostname, opts.namespace, err = repository.ParseRemoteRepository(args[0]); err != nil {
					return fmt.Errorf("could not parse repository path: %w", err)
				}
			}
			if opts.layout != "" {
				return listLayoutRepository(cmd, &opts)
			}
			return listRepository(cmd, &opts)
		},
	}

	cmd.Flags().StringVar(&opts.last, "last", "", "start after the repository specified by `last`")
	cmd.Flags().IntVar(&opts.limit, "limit", 0, "maximum number of repositories to list")
	option.MarkExperimental(cmd.Flags(), "limit")
	cmd.Flags().StringVar(&opts.layout, "oci-layout-path", "", "list the repositories in the OCI image layout at `path`")
	option.MarkExperimental(cmd.Flags(), "oci-layout-path")
	option.AddDeprecatedVerboseFlag(cmd.Flags())
	opts.SetTypes(option.FormatTypeText, option.FormatTypeJSON, option.FormatTypeGoTemplate)
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Remote)
}

func listRepository(cmd *cobra.Command, opts *repositoryOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	reg, err := opts.NewRegistry(opts.hostname, opts.Common, logger)
	if err != nil {
		return err
	}

	handler, err := display.NewRepoListHandler(opts.Printer, opts.Format, reg.Reference.Registry, opts.namespace)
	if err != nil {
		return err
	}
	return doListRepository(ctx, reg, opts.last, opts.namespace, handler, opts.limit)
}

func doListRepository(ctx context.Context, reg *remote.Registry, last, namespace string, handler metadata.RepoListHandler, limit int) error {
	var emitted int
	err := reg.Repositories(ctx, scopeLast(last, namespace), func(repos []string) error {
		for _, repo := range repos {
			if namespace == "" || strings.HasPrefix(repo, namespace) {
				if err := handler.OnRepositoryListed(repo); err != nil {
					return err
				}
				emitted++
				if limit > 0 && emitted >= limit {
					return errLimitReached
				}
			}
		}
		return nil
	})

	if errors.Is(err, errLimitReached) {
		return handler.Render()
	}
	if err != nil {
		var repoErr error
		if namespace != "" {
			repoErr = fmt.Errorf("could not list repositories for %q with prefix %q", reg.Reference.Host(), namespace)
		} else {
			repoErr = fmt.Errorf("could not list repositories for %q", reg.Reference.Host())
		}
		return errors.Join(repoErr, err)
	}

	return handler.Render()
}

func listLayoutRepository(cmd *cobra.Command, opts *repositoryOptions) error {
	ctx, _ := command.GetLogger(cmd, &opts.Common)
	info, err := os.Stat(opts.layout)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("invalid argument %q: failed to find path %q: %w", opts.layout, opts.layout, err)
		}
		return err
	}
	var store *oci.ReadOnlyStore
	if info.IsDir() {
		store, err = oci.NewFromFS(ctx, os.DirFS(opts.layout))
	} else {
		store, err = oci.NewFromTar(ctx, opts.layout)
	}
	if err != nil {
		return err
	}
	handler, err := display.NewRepoListHandler(opts.Printer, opts.Format, opts.hostname, opts.namespace)
	if err != nil {
		return err
	}
	return doListLayoutRepository(ctx, store, opts.hostname, opts.last, opts.namespace, handler, opts.limit)
}

// doListLayoutRepository lists the repositories of the repository-qualified
// tags (<registry>/<repository>:<tag>) in an OCI layout. Other tags are skipped.
// If hostname is set, only its repositories are listed, without the registry.
func doListLayoutRepository(ctx context.Context, lister registry.TagLister, hostname, last, namespace string, handler metadata.RepoListHandler, limit int) error {
	set := make(map[string]struct{})
	err := lister.Tags(ctx, "", func(tags []string) error {
		for _, tag := range tags {
			ref, err := properties.NewReference(tag)
			if err != nil || ref.Tag == "" || (hostname != "" && ref.Registry != hostname) {
				continue
			}
			if hostname != "" {
				set[ref.Repository] = struct{}{}
			} else {
				set[ref.Registry+"/"+ref.Repository] = struct{}{}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	repos := slices.Sorted(maps.Keys(set))
	if last = scopeLast(last, namespace); last != "" {
		repos = slices.DeleteFunc(repos, func(repo string) bool { return repo <= last })
	}
	// Apply namespace filtering before limiting so the limit counts only
	// repositories that match the requested namespace.
	if namespace != "" {
		filtered := make([]string, 0, len(repos))
		for _, repo := range repos {
			if strings.HasPrefix(repo, namespace) {
				filtered = append(filtered, repo)
			}
		}
		repos = filtered
	}
	if limit > 0 && len(repos) > limit {
		repos = repos[:limit]
	}
	if err := emitRepositories(repos, namespace, handler); err != nil {
		return err
	}
	return handler.Render()
}
