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

package match

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
)

// status represents the expected value of first field in the status log.
type status = string

// StateKey represents the expected value of second and third fields in status log.
type StateKey struct {
	Digest string
	Name   string
}

type state uintptr

var lastState uintptr

func newState() state {
	return state(atomic.AddUintptr(&lastState, 1))
}

type edge struct {
	from state
	to   state
}

// stateMachine with edges named after known status.
type stateMachine struct {
	edges map[status][]edge
	start state
	end   state
}

// commandStatePaths maps a full ORAS command name (including subcommands) to
// its valid status transition paths.
var commandStatePaths = map[string][][]string{
	"push": {
		{"Uploading", "Uploaded"},
		{"Exists"},
		{"Skipped"},
	},
	"attach": {
		{"Uploading", "Uploaded"},
		{"Exists"},
		{"Skipped"},
	},
	"pull": {
		{"Downloading", "Downloaded"},
		{"Downloading", "Processing", "Downloaded"},
		{"Skipped"},
		{"Restored"},
	},
	"copy": {
		{"Copying", "Copied"},
		{"Skipped"},
		{"Exists"},
		{"Mounted"},
	},
	"cp": {
		{"Copying", "Copied"},
		{"Skipped"},
		{"Exists"},
		{"Mounted"},
	},
	"backup": {
		{"Pulling", "Pulled"},
		{"Skipped"},
		{"Exists"},
	},
	"restore": {
		{"Pushing", "Pushed"},
		{"Skipped"},
		{"Exists"},
	},
	"manifest push": {
		{"Uploading", "Uploaded"},
		{"Exists"},
	},
	"blob push": {
		{"Uploading", "Uploaded"},
		{"Exists"},
	},
}

var maxCommandDepth = computeMaxCommandDepth(commandStatePaths)

func computeMaxCommandDepth(cmds map[string][][]string) int {
	maxDepth := 0
	for cmd := range cmds {
		if depth := len(strings.Fields(cmd)); depth > maxDepth {
			maxDepth = depth
		}
	}
	return maxDepth
}

// leadingCommandArgs extracts leading non-empty, non-flag tokens up to limit.
func leadingCommandArgs(args []string, limit int) []string {
	var tokens []string
	for _, arg := range args {
		if arg == "" || strings.HasPrefix(arg, "-") {
			break
		}
		tokens = append(tokens, arg)
		if len(tokens) == limit {
			break
		}
	}
	return tokens
}

func resolveCommandPaths(args []string) ([][]string, bool) {
	tokens := leadingCommandArgs(args, maxCommandDepth)
	for n := len(tokens); n > 0; n-- {
		if paths, ok := commandStatePaths[strings.Join(tokens[:n], " ")]; ok {
			return paths, true
		}
	}
	return nil, false
}

func newStateMachine(args []string) (*stateMachine, error) {
	paths, ok := resolveCommandPaths(args)
	if !ok {
		tokens := leadingCommandArgs(args, maxCommandDepth)
		return nil, fmt.Errorf("unrecognized cmd name %q", strings.Join(tokens, " "))
	}

	sm := &stateMachine{
		start: newState(),
		end:   newState(),
		edges: make(map[string][]edge),
	}
	for _, p := range paths {
		sm.addPath(p...)
	}
	return sm, nil
}

func findState(from state, edges []edge) *edge {
	for _, e := range edges {
		if e.from == from {
			return &e
		}
	}
	return nil
}

func (opts *stateMachine) addPath(statuses ...string) {
	last := opts.start
	len := len(statuses)
	for i, status := range statuses {
		e := findState(last, opts.edges[status])
		if e == nil {
			// new edge
			if i == len-1 {
				e = &edge{from: last, to: opts.end}
			} else {
				e = &edge{from: last, to: newState()}
			}
			opts.edges[status] = append(opts.edges[status], *e)
		}
		last = e.to
	}
}

type statusMatcher struct {
	states       map[StateKey]state
	endResult    map[status][]StateKey
	successCount int
	verbose      bool

	*stateMachine
}

// NewStatusMatcher generates an instance for matchable status logs.
func NewStatusMatcher(keys []StateKey, args []string, verbose bool, expectSuccessCount int) *statusMatcher {
	sm, err := newStateMachine(args)
	if err != nil {
		ginkgo.Fail(err.Error())
	}
	s := statusMatcher{
		states:       make(map[StateKey]state),
		endResult:    make(map[string][]StateKey),
		stateMachine: sm,
		successCount: expectSuccessCount,
		verbose:      verbose,
	}
	for _, k := range keys {
		s.states[k] = s.start
	}
	return &s
}

// switchState moves a node forward in the state machine graph.
func (s *statusMatcher) switchState(st status, key StateKey) {
	// load state
	now, ok := s.states[key]
	gomega.Expect(ok).To(gomega.BeTrue(), fmt.Sprintf("should find state node for %v", key))

	// find next
	e := findState(now, s.edges[st])
	gomega.Expect(e).NotTo(gomega.BeNil(), fmt.Sprintf("state node not matching for %v, %v", st, key))

	// switch
	s.states[key] = e.to
	if e.to == s.end {
		// collect last state for matching
		s.endResult[st] = append(s.endResult[st], key)
	}
}

// Match checks text status output.
func (s *statusMatcher) Match(got *gbytes.Buffer) {
	lines := strings.Split(string(got.Contents()), "\n")
	for _, line := range lines {
		// get state key
		fields := strings.Fields(string(line))

		cnt := len(fields)
		if cnt == 2 && !s.verbose {
			// media type is hidden, add it
			fields = append(fields, "")
		}
		if cnt <= 2 || cnt > 3 {
			continue
		}
		key := StateKey{fields[1], fields[2]}
		if _, ok := s.states[key]; !ok {
			// ignore other logs
			continue
		}

		s.switchState(fields[0], key)
	}

	successCnt := 0
	for _, v := range s.endResult {
		successCnt += len(v)
	}
	gomega.Expect(successCnt).To(gomega.Equal(s.successCount), "status output doesn't match")
}
