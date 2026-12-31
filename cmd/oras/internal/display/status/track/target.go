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
	"context"
	"errors"
	"io"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	sprogress "oras.land/oras/cmd/oras/internal/display/status/progress"
	"oras.land/oras/internal/progress"
)

// GraphTarget is a tracked oras.GraphTarget.
type GraphTarget interface {
	oras.GraphTarget
	io.Closer
	Report(desc ocispec.Descriptor, state progress.State) error
}

type graphTarget struct {
	oras.GraphTarget
	manager progress.Manager
}

type referenceGraphTarget struct {
	*graphTarget
}

type mounterGraphTarget struct {
	*graphTarget
	registry.Mounter
}

type referenceMounterGraphTarget struct {
	*referenceGraphTarget
	registry.Mounter
}

type unsafePusher struct {
	gt     *graphTarget
	pusher content.UnsafePusher
}

type unsafePusherGraphTarget struct {
	*graphTarget
	*unsafePusher
}

type referenceUnsafePusherGraphTarget struct {
	*referenceGraphTarget
	*unsafePusher
}

type mounterUnsafePusherGraphTarget struct {
	*mounterGraphTarget
	*unsafePusher
}

type referenceMounterUnsafePusherGraphTarget struct {
	*referenceMounterGraphTarget
	*unsafePusher
}

// NewTarget creates a new tracked Target.
func NewTarget(t oras.GraphTarget, prompts map[progress.State]string, tty console.Terminal) (GraphTarget, error) {
	manager, err := sprogress.NewManager(tty, prompts)
	if err != nil {
		return nil, err
	}
	return NewTargetWithManager(t, manager), nil
}

// NewTargetWithManager creates a new tracked Target that reports to manager.
// Closing the target closes the manager.
func NewTargetWithManager(t oras.GraphTarget, manager progress.Manager) GraphTarget {
	gt := &graphTarget{
		GraphTarget: t,
		manager:     manager,
	}

	var up *unsafePusher
	if pusher, ok := t.(content.UnsafePusher); ok {
		up = &unsafePusher{
			gt:     gt,
			pusher: pusher,
		}
	}
	mounter, canMount := t.(registry.Mounter)
	if _, ok := t.(registry.ReferencePusher); ok {
		rgt := &referenceGraphTarget{graphTarget: gt}
		if canMount {
			rmgt := &referenceMounterGraphTarget{referenceGraphTarget: rgt, Mounter: mounter}
			if up != nil {
				return &referenceMounterUnsafePusherGraphTarget{referenceMounterGraphTarget: rmgt, unsafePusher: up}
			}
			return rmgt
		}
		if up != nil {
			return &referenceUnsafePusherGraphTarget{referenceGraphTarget: rgt, unsafePusher: up}
		}
		return rgt
	}
	if canMount {
		mgt := &mounterGraphTarget{graphTarget: gt, Mounter: mounter}
		if up != nil {
			return &mounterUnsafePusherGraphTarget{mounterGraphTarget: mgt, unsafePusher: up}
		}
		return mgt
	}
	if up != nil {
		return &unsafePusherGraphTarget{graphTarget: gt, unsafePusher: up}
	}
	return gt
}

// Push pushes the content to the base oras.GraphTarget with tracking.
func (t *graphTarget) Push(ctx context.Context, expected ocispec.Descriptor, content io.Reader) error {
	r, err := newReader(content, expected, t.manager)
	if err != nil {
		return err
	}
	defer r.StopTracker()
	if err := progress.Start(r.Tracker()); err != nil {
		return err
	}
	if err := t.GraphTarget.Push(ctx, expected, r.content()); err != nil {
		if errors.Is(err, errdef.ErrAlreadyExists) {
			// allowed error types in oras-go oci and memory store
			if doneErr := progress.Done(r.Tracker()); doneErr != nil {
				return doneErr
			}
			return err
		}
		_ = r.Tracker().Fail(err)
		return err
	}
	return progress.Done(r.Tracker())
}

// PushReference pushes the content to the base oras.GraphTarget with tracking.
func (rgt *referenceGraphTarget) PushReference(ctx context.Context, expected ocispec.Descriptor, content io.Reader, reference string) error {
	r, err := newReader(content, expected, rgt.manager)
	if err != nil {
		return err
	}
	defer r.StopTracker()
	if err := progress.Start(r.Tracker()); err != nil {
		return err
	}
	if err := rgt.GraphTarget.(registry.ReferencePusher).PushReference(ctx, expected, r, reference); err != nil {
		if errors.Is(err, errdef.ErrAlreadyExists) {
			if doneErr := progress.Done(r.Tracker()); doneErr != nil {
				return doneErr
			}
			return err
		}
		_ = r.Tracker().Fail(err)
		return err
	}
	return progress.Done(r.Tracker())
}

// UnsafePush pushes content whose descriptor is not fully known in advance to
// the base content.UnsafePusher with tracking.
func (u *unsafePusher) UnsafePush(ctx context.Context, expected ocispec.Descriptor, content io.Reader) (ocispec.Descriptor, error) {
	r, err := newReader(content, expected, u.gt.manager)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	defer r.StopTracker()
	if err := progress.Start(r.Tracker()); err != nil {
		return ocispec.Descriptor{}, err
	}
	desc, err := u.pusher.UnsafePush(ctx, expected, r)
	if err != nil {
		if errors.Is(err, errdef.ErrAlreadyExists) {
			if updateErr := r.Tracker().Update(unsafePushStatus(progress.StateExists, desc)); updateErr != nil {
				return ocispec.Descriptor{}, updateErr
			}
			return desc, err
		}
		_ = r.Tracker().Fail(err)
		return ocispec.Descriptor{}, err
	}
	if err := r.Tracker().Update(unsafePushStatus(progress.StateTransmitted, desc)); err != nil {
		return ocispec.Descriptor{}, err
	}
	return desc, nil
}

func unsafePushStatus(state progress.State, desc ocispec.Descriptor) progress.Status {
	st := progress.Status{
		State:  state,
		Offset: -1,
	}
	if desc.Digest != "" {
		st.Descriptor = &desc
		if desc.Size >= 0 {
			st.Offset = desc.Size
		}
	}
	return st
}

// Close closes the tracking manager.
func (t *graphTarget) Close() error {
	return t.manager.Close()
}

// Report prompts the user with the provided state and descriptor.
func (t *graphTarget) Report(desc ocispec.Descriptor, state progress.State) error {
	tracker, err := t.manager.Track(desc)
	if err != nil {
		return err
	}
	if err = tracker.Update(progress.Status{
		State:  state,
		Offset: desc.Size,
	}); err != nil {
		_ = tracker.Close()
		return err
	}
	return tracker.Close()
}
