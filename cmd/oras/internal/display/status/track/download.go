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
package track

import (
	"io"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	"oras.land/oras/internal/progress"
)

// Download copies the content of desc from reader to writer and verifies it,
// showing the progress on tty unless tty is nil. The content is verified at
// its end, after it has been written.
func Download(writer io.Writer, reader io.Reader, desc ocispec.Descriptor, tty console.Terminal) error {
	vr := content.NewVerifyReader(reader, desc)
	if tty == nil {
		// none TTY output
		if _, err := io.Copy(writer, vr); err != nil {
			return err
		}
	} else {
		// TTY output
		trackedReader, err := NewReader(vr, desc, "Downloading", "Downloaded ", tty)
		if err != nil {
			return err
		}
		defer trackedReader.StopManager()
		if err := progress.Start(trackedReader.Tracker()); err != nil {
			return err
		}
		if _, err = io.Copy(writer, trackedReader); err != nil {
			return err
		}
		if err := progress.Done(trackedReader.Tracker()); err != nil {
			return err
		}
	}
	return vr.Verify()
}
