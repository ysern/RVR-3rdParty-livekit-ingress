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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"
)

// dropOnce loses one sequence number on the media stream, as a lossy link would, and lets a retransmission of it on
// the RTX stream through. A resend on the media stream itself, which Pion's NACK responder makes when no RTX is
// negotiated, is lost too: GStreamer's whipclientsink, which publishes the Cast, retransmits only by RTX.
type dropOnce struct {
	interceptor.NoOp
	seq     uint16
	dropped atomic.Bool
}

func (d *dropOnce) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		if header.SSRC == info.SSRC && header.SequenceNumber == d.seq {
			d.dropped.Store(true)
			return len(payload), nil
		}
		return writer.Write(header, payload, a)
	})
}

type dropOnceFactory struct{ d *dropOnce }

func (f dropOnceFactory) NewInterceptor(string) (interceptor.Interceptor, error) { return f.d, nil }

// newLossyPublisher is newPublisher with dropOnce beneath the NACK responder: the responder keeps the packet the
// link then loses.
func newLossyPublisher(t *testing.T, drop *dropOnce) (*webrtc.PeerConnection, *webrtc.TrackLocalStaticRTP) {
	t.Helper()

	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}}
	require.NoError(t, m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f", RTCPFeedback: fb},
		PayloadType: publisherH264PT,
	}, webrtc.RTPCodecTypeVideo))
	require.NoError(t, m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: "apt=97"},
		PayloadType:        publisherRTXPT,
	}, webrtc.RTPCodecTypeVideo))

	i := &interceptor.Registry{}
	i.Add(dropOnceFactory{drop})
	require.NoError(t, webrtc.RegisterDefaultInterceptors(m, i))

	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(i)).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "cast")
	require.NoError(t, err)
	transceiver, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	require.NoError(t, err)

	// Pion's interceptors see RTCP only as it is read: the NACK responder answers nothing unless someone reads.
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := transceiver.Sender().Read(buf); err != nil {
				return
			}
		}
	}()

	return pc, track
}

// A packet lost between the publisher and the Ingress is read from the Ingress's track after all, under its own
// sequence number, once a NACK for it reaches the publisher. Forwarding without transcoding, the Ingress registers no
// NACK generator: the NACK is the SFU's, which the Ingress writes upstream as it is (writeRTCPUpstream). The test
// writes it the same way, on the Ingress's peer connection.
func TestWHIPLostPacketIsRetransmittedToTheTrack(t *testing.T) {
	const first, lost, count = uint16(1000), uint16(1010), 60

	drop := &dropOnce{seq: lost}
	pub, track := newLossyPublisher(t, drop)
	defer pub.Close()
	ingress := newIngressPeerConnection(t)
	defer ingress.Close()

	var (
		mu       sync.Mutex
		received = map[uint16]int{}
		gotLost  = make(chan struct{})
		closed   atomic.Bool
	)
	ingress.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		nacked := false
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			mu.Lock()
			received[pkt.SequenceNumber]++
			mu.Unlock()
			if pkt.SequenceNumber == lost && closed.CompareAndSwap(false, true) {
				close(gotLost)
			}
			if !nacked && pkt.SequenceNumber == lost+1 {
				nacked = true
				_ = ingress.WriteRTCP([]rtcp.Packet{&rtcp.TransportLayerNack{
					MediaSSRC: uint32(remote.SSRC()),
					Nacks:     rtcp.NackPairsFromSequenceNumbers([]uint16{lost}),
				}})
			}
		}
	})

	answerTo(t, pub, ingress)

	connected := make(chan struct{})
	var once sync.Once
	pub.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	if pub.ConnectionState() == webrtc.PeerConnectionStateConnected {
		once.Do(func() { close(connected) })
	}
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the publisher never connected")
	}

	go func() {
		for n := 0; n < count; n++ {
			_ = track.WriteRTP(&rtp.Packet{
				Header:  rtp.Header{Version: 2, SequenceNumber: first + uint16(n), Timestamp: uint32(n) * 3000, Marker: true},
				Payload: []byte{0x65, 0x88, 0x84, byte(n)},
			})
			time.Sleep(10 * time.Millisecond)
		}
	}()

	select {
	case <-gotLost:
	case <-time.After(5 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		require.FailNow(t, "the lost packet never reached the track", "dropped: %v, received: %d packets",
			drop.dropped.Load(), len(received))
	}

	require.True(t, drop.dropped.Load(), "the link lost nothing")
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, received[lost], "the lost packet, once")
}
