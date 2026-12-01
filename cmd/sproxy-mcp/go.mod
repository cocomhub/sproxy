module github.com/cocomhub/sproxy/cmd/sproxy-mcp

go 1.27

replace github.com/cocomhub/sproxy => ../../

require (
	github.com/cocomhub/buildinfo v0.0.1
	github.com/cocomhub/sproxy v0.0.0-00010101000000-000000000000
	github.com/spf13/cobra v1.10.2
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/sync v0.23.0 // indirect
	golang.org/x/text v0.42.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs => ../../pkg/volume/ext/baidupcs
