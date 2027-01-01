module github.com/cocomhub/sproxy/web/e2e

go 1.27

require (
	github.com/cocomhub/sproxy v0.0.0
	github.com/mxschmitt/playwright-go v0.6401.0
)

replace github.com/cocomhub/sproxy => ../../

require (
	github.com/andybalholm/brotli v1.3.0 // indirect
	github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs v0.22.0 // indirect
	github.com/deckarep/golang-set/v2 v2.8.0 // indirect
	github.com/go-stack/stack v1.8.1 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/kr/text v0.2.0 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs => ../../pkg/volume/ext/baidupcs

replace github.com/cocomhub/sproxy/pkg/tunnel/xfer/ext/ws => ../../pkg/tunnel/xfer/ext/ws
