module github.com/cocomhub/sproxy/pkg/authn/ext/oidcldap

go 1.27

replace github.com/cocomhub/sproxy => ../../../..

require (
	github.com/cocomhub/sproxy v0.0.0
	github.com/go-ldap/ldap/v3 v3.4.15
	golang.org/x/oauth2 v0.38.0
)

require (
	github.com/Azure/go-ntlmssp v0.1.1 // indirect
	github.com/go-asn1-ber/asn1-ber v1.5.8 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/stretchr/testify v1.12.1 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.59.0 // indirect
)
