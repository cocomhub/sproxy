module github.com/cocomhub/sproxy/pkg/tunnel/mesh

go 1.27

require (
	github.com/cocomhub/sproxy v0.12.0
	github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/webrtc v0.0.0-20260916140748-05a90dbce3b0
	github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/ws v0.0.0-00010101000000-000000000000
	golang.org/x/net v0.65.0
	golang.org/x/sys v0.51.0
)

require (
	github.com/coder/websocket v1.8.17 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/pion/datachannel v1.6.4 // indirect
	github.com/pion/dtls/v3 v3.1.16 // indirect
	github.com/pion/ice/v4 v4.4.11 // indirect
	github.com/pion/interceptor v0.1.53 // indirect
	github.com/pion/logging v0.2.4 // indirect
	github.com/pion/mdns/v2 v2.2.2 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtcp v1.2.21 // indirect
	github.com/pion/rtp v1.10.6 // indirect
	github.com/pion/sctp v1.12.4 // indirect
	github.com/pion/sdp/v3 v3.0.20 // indirect
	github.com/pion/srtp/v3 v3.1.3 // indirect
	github.com/pion/stun/v4 v4.0.1 // indirect
	github.com/pion/transport/v5 v5.1.7 // indirect
	github.com/pion/turn/v5 v5.1.5 // indirect
	github.com/pion/webrtc/v4 v4.2.32 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace (
	github.com/cocomhub/sproxy => ../../..
	github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/webrtc => ../../../pkg/tunnel/xfer/ext/webrtc
	github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/ws => ../../../pkg/tunnel/xfer/ext/ws
	github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs => ../../../pkg/volume/ext/baidupcs
)
