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

package manifest

import (
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/root/manifest/index"
)

func Cmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "manifest [command]",
		Short: "Manifest operations",
	}

	cmd.AddCommand(
		deleteCmd(),
		fetchCmd(),
		fetchConfigCmd(),
		pushCmd(),
		updateCmd(),
		index.Cmd(),
	)
	return command.Group(cmd)
}
