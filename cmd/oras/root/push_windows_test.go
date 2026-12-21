//go:build windows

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
	"strings"
	"testing"
)

func Test_pushCmd_stdin_rootedName_windows(t *testing.T) {
	for _, name := range []string{`\out.txt`, `/out.txt`} {
		err := runPushCmdWithStdin(t, strings.NewReader("data"), "--stdin-name", name, "localhost:5000/test:v1", "-")
		if err == nil || !strings.Contains(err.Error(), "absolute file paths are insecure") {
			t.Errorf("--stdin-name %q error = %v, want the absolute path error", name, err)
		}
	}
}
