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

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/root"
)

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Restore the default signal behaviour once the first signal arrives, so a
	// second Ctrl-C terminates the process instead of being caught and ignored.
	go func() {
		<-ctx.Done()
		stop()
	}()
	cmd := root.New()
	if err := cmd.ExecuteContext(ctx); err != nil {
		return exitCode(cmd, os.Args[1:], err)
	}
	return oerrors.ExitCodeOK
}

// exitCode maps an error from executing cmd to the process exit code. Cobra
// reports an unknown root command as an error from Find before the command
// runs; that is a usage error.
func exitCode(cmd *cobra.Command, args []string, err error) int {
	if err == nil {
		return oerrors.ExitCodeOK
	}
	if _, _, findErr := cmd.Find(args); findErr != nil {
		return oerrors.ExitCodeUsage
	}
	return oerrors.ExitCode(err)
}

func main() {
	os.Exit(run())
}
