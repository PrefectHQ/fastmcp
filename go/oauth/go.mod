module github.com/prefectlabs/fastmcp-go/oauth

go 1.26.0

replace github.com/prefectlabs/fastmcp-go => ../

replace github.com/prefectlabs/fastmcp-go/store/redis => ../store/redis

require (
	github.com/golang-jwt/jwt/v5 v5.4.0
	github.com/prefectlabs/fastmcp-go v0.0.0-00010101000000-000000000000
	github.com/prefectlabs/fastmcp-go/store/redis v0.0.0-00010101000000-000000000000
	github.com/redis/go-redis/v9 v9.24.1
	golang.org/x/net v0.65.0
	golang.org/x/oauth2 v0.35.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/fernet/fernet-go v0.0.0-20240119011108-303da6aec611 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/modelcontextprotocol/go-sdk v1.9.1 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sync v0.20.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/time v0.15.0 // indirect
)
