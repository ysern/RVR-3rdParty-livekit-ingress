// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package whip

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSequenceTrackerCountsGapsOnce(t *testing.T) {
	var s sequenceTracker

	require.Equal(t, int64(0), s.lost(100), "the first packet")
	require.Equal(t, int64(0), s.lost(101), "the next")
	require.Equal(t, int64(2), s.lost(104), "102 and 103 missing")
	require.Equal(t, int64(0), s.lost(105))
}

func TestSequenceTrackerLatePacketIsNoNewGap(t *testing.T) {
	var s sequenceTracker

	s.lost(100)
	require.Equal(t, int64(1), s.lost(102), "101 missing")
	// 101 arrives late, retransmitted: it is not a gap of its own, and the packet after 102 is no gap either.
	require.Equal(t, int64(0), s.lost(101))
	require.Equal(t, int64(0), s.lost(103))
}

func TestSequenceTrackerWraps(t *testing.T) {
	var s sequenceTracker

	s.lost(65534)
	require.Equal(t, int64(0), s.lost(65535))
	require.Equal(t, int64(0), s.lost(0), "the wrap is no gap")
	require.Equal(t, int64(1), s.lost(2), "1 missing")
	require.Equal(t, int64(0), s.lost(65535), "a late packet from before the wrap")
	require.Equal(t, int64(0), s.lost(3))
}
