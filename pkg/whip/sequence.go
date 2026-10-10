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

// sequenceTracker counts the packets missing between one RTP sequence number and the next. A packet older than the
// newest seen, a retransmission that repairs a gap already counted, adds nothing and moves nothing.
type sequenceTracker struct {
	last  uint16
	valid bool
}

// lost reports how many packets are missing before sn, and remembers sn if it is the newest.
func (s *sequenceTracker) lost(sn uint16) int64 {
	if !s.valid {
		s.last, s.valid = sn, true
		return 0
	}

	diff := sn - s.last
	if diff == 0 || diff >= 0x8000 {
		// A duplicate, or older than the newest: a late or retransmitted packet.
		return 0
	}

	s.last = sn
	return int64(diff - 1)
}
