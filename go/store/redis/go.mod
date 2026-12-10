module github.com/prefectlabs/fastmcp-go/store/redis

go 1.26.0

require (
	github.com/prefectlabs/fastmcp-go v0.0.0-00010101000000-000000000000
	github.com/redis/go-redis/v9 v9.24.1
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/fernet/fernet-go v0.0.0-20240119011108-303da6aec611 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/prefectlabs/fastmcp-go => ../../
