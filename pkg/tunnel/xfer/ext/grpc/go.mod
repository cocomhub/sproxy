module github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/grpc

go 1.27

replace github.com/cocomhub/sproxy => ../../../../..

require google.golang.org/grpc v1.84.0

require (
	golang.org/x/net v0.60.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/text v0.42.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260911204522-f61a6ca850bd // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
