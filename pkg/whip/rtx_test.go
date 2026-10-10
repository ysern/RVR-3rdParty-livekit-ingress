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
	"strings"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/stretchr/testify/require"
)

const (
	publisherH264PT = 97
	publisherRTXPT  = 99
)

// newPublisherAPI is a WHIP publisher as GStreamer's whipclientsink offers: H.264 with NACK, and RTX for it.
func newPublisherAPI(t *testing.T, withRTX bool) *webrtc.API {
	t.Helper()

	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
	require.NoError(t, m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f", RTCPFeedback: fb},
		PayloadType: publisherH264PT,
	}, webrtc.RTPCodecTypeVideo))
	if withRTX {
		require.NoError(t, m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: "apt=97"},
			PayloadType:        publisherRTXPT,
		}, webrtc.RTPCodecTypeVideo))
	}

	i := &interceptor.Registry{}
	require.NoError(t, webrtc.RegisterDefaultInterceptors(m, i))

	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(i))
}

// newIngressAPI is the WHIP side as whipHandler builds it when it forwards without transcoding.
func newIngressAPI(t *testing.T) *webrtc.API {
	t.Helper()

	m, err := newMediaEngine()
	require.NoError(t, err)

	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(&interceptor.Registry{}))
}

func newIngressPeerConnection(t *testing.T) *webrtc.PeerConnection {
	t.Helper()

	pc, err := newIngressAPI(t).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	for _, typ := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		_, err := pc.AddTransceiverFromKind(typ, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
		require.NoError(t, err)
	}

	return pc
}

func newPublisher(t *testing.T, withRTX bool) (*webrtc.PeerConnection, *webrtc.TrackLocalStaticRTP) {
	t.Helper()

	pc, err := newPublisherAPI(t, withRTX).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "cast")
	require.NoError(t, err)
	_, err = pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	require.NoError(t, err)

	return pc, track
}

// answerTo has the Ingress's side answer the publisher's offer, both gathered, and returns the parsed answer.
func answerTo(t *testing.T, pub, ingress *webrtc.PeerConnection) *sdp.SessionDescription {
	t.Helper()

	offer, err := pub.CreateOffer(nil)
	require.NoError(t, err)
	pubGathered := webrtc.GatheringCompletePromise(pub)
	require.NoError(t, pub.SetLocalDescription(offer))
	<-pubGathered

	require.NoError(t, ingress.SetRemoteDescription(*pub.LocalDescription()))
	answer, err := ingress.CreateAnswer(nil)
	require.NoError(t, err)
	ingressGathered := webrtc.GatheringCompletePromise(ingress)
	require.NoError(t, ingress.SetLocalDescription(answer))
	<-ingressGathered
	require.NoError(t, pub.SetRemoteDescription(*ingress.LocalDescription()))

	parsed, err := ingress.LocalDescription().Unmarshal()
	require.NoError(t, err)

	return parsed
}

func videoMedia(t *testing.T, s *sdp.SessionDescription) *sdp.MediaDescription {
	t.Helper()

	for _, m := range s.MediaDescriptions {
		if m.MediaName.Media == "video" {
			return m
		}
	}
	require.FailNow(t, "no video media in the answer")

	return nil
}

func attributes(m *sdp.MediaDescription, key string) []string {
	var values []string
	for _, a := range m.Attributes {
		if a.Key == key {
			values = append(values, a.Value)
		}
	}

	return values
}

func TestWHIPAnswerKeepsThePublishersRTX(t *testing.T) {
	pub, _ := newPublisher(t, true)
	defer pub.Close()
	ingress := newIngressPeerConnection(t)
	defer ingress.Close()

	video := videoMedia(t, answerTo(t, pub, ingress))

	require.Contains(t, video.MediaName.Formats, "97")
	require.Contains(t, video.MediaName.Formats, "99", "the answer declines the publisher's RTX")
	require.Contains(t, attributes(video, "rtpmap"), "99 rtx/90000")
	require.Contains(t, attributes(video, "fmtp"), "99 apt=97")
	require.Contains(t, attributes(video, "rtcp-fb"), "97 nack")
}

func TestWHIPAnswerWithoutRTXOfferedIsH264Alone(t *testing.T) {
	pub, _ := newPublisher(t, false)
	defer pub.Close()
	ingress := newIngressPeerConnection(t)
	defer ingress.Close()

	video := videoMedia(t, answerTo(t, pub, ingress))

	require.Equal(t, []string{"97"}, video.MediaName.Formats)
	for _, rtpmap := range attributes(video, "rtpmap") {
		require.False(t, strings.Contains(rtpmap, "rtx"), "rtx answered though not offered: %s", rtpmap)
	}
}
