//go:build !unix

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

package output

import "io/fs"

// checkPrivateDir is not available on this platform, where the user cache
// directory is private to the user by default (e.g. %LocalAppData% on Windows).
func checkPrivateDir(fs.FileInfo, int) error {
	return nil
}
