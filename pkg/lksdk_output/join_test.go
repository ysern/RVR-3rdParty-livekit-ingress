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

package lksdk_output

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/pion/dtls/v3"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"
)

// The room's connection is joined with the SDK's publisher transport as the offerer, and so as the controlling ICE
// agent. The server answers and checks at once, and trickles its own candidates after: its first check reaches the
// ingress before the candidate for the same address, and the ingress first knows that address as peer-reflexive.
// RFC 8838, section 11.4: once the trickled candidate arrives, the agent replaces the peer-reflexive one with it, so
// the pair is nominated as soon as it succeeds. An agent that kept the peer-reflexive candidate would nominate the pair
// only after its peer-reflexive acceptance wait.
const (
	serverCandidatesLate = 50 * time.Millisecond
	joinedWithin         = 500 * time.Millisecond
)

// loopbackOnly keeps both ends' candidates on loopback, UDP over IPv4: the test needs no other interface.
func loopbackOnly(se *webrtc.SettingEngine) {
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
}

// newRoomOfferer is a PeerConnection set up as the SDK sets up its publisher transport: no acceptance wait of its own
// for any candidate type.
func newRoomOfferer(t *testing.T) *webrtc.PeerConnection {
	se := webrtc.SettingEngine{}
	se.SetSRTPProtectionProfiles(dtls.SRTP_AEAD_AES_128_GCM, dtls.SRTP_AES128_CM_HMAC_SHA1_80)
	se.SetDTLSRetransmissionInterval(100 * time.Millisecond)
	se.SetICETimeouts(10*time.Second, 5*time.Second, 2*time.Second)
	loopbackOnly(&se)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	return pc
}

func newServerAnswerer(t *testing.T) *webrtc.PeerConnection {
	se := webrtc.SettingEngine{}
	loopbackOnly(&se)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	return pc
}

func TestRoomConnectionIsUpOnceTheServersTrickledCandidateReplacesThePeerReflexiveOne(t *testing.T) {
	offerer := newRoomOfferer(t)
	defer func() { _ = offerer.Close() }()
	answerer := newServerAnswerer(t)
	defer func() { _ = answerer.Close() }()

	var mu sync.Mutex
	var firstCheckAt, connectedAt time.Time
	checking := make(chan struct{})
	connected := make(chan struct{})
	answerer.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		if s == webrtc.ICEConnectionStateChecking {
			mu.Lock()
			if firstCheckAt.IsZero() {
				firstCheckAt = time.Now()
				close(checking)
			}
			mu.Unlock()
		}
	})
	offerer.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateConnected {
			mu.Lock()
			if connectedAt.IsZero() {
				connectedAt = time.Now()
				close(connected)
			}
			mu.Unlock()
		}
	})

	// The server's candidates reach the offerer late, one by one; its answer carries none.
	answerer.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		init := c.ToJSON()
		time.AfterFunc(serverCandidatesLate, func() { _ = offerer.AddICECandidate(init) })
	})

	// The SDK's publisher transport opens its data channels before it offers.
	_, err := offerer.CreateDataChannel("_reliable", nil)
	require.NoError(t, err)

	// The offerer's candidates reach the server at once: with its offer.
	offer, err := offerer.CreateOffer(nil)
	require.NoError(t, err)
	gathered := webrtc.GatheringCompletePromise(offerer)
	require.NoError(t, offerer.SetLocalDescription(offer))
	<-gathered
	require.NoError(t, answerer.SetRemoteDescription(*offerer.LocalDescription()))
	answer, err := answerer.CreateAnswer(nil)
	require.NoError(t, err)
	require.NoError(t, answerer.SetLocalDescription(answer))
	require.NoError(t, offerer.SetRemoteDescription(answer))

	select {
	case <-checking:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never started its checks")
	}
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("the room's connection never came up")
	}

	mu.Lock()
	took := connectedAt.Sub(firstCheckAt)
	mu.Unlock()
	require.Less(t, took, joinedWithin, "connected %v after the server's first check", took)

	pair, err := offerer.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	require.NoError(t, err)
	require.NotNil(t, pair)
	require.Equal(t, webrtc.ICECandidateTypeHost, pair.Remote.Typ, "the pair's remote candidate is %s", pair.Remote)
}
