package oauth_test

import (
	"fmt"
	"log/slog"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

func ExampleDeriveSigningKey() {
	// Without a configured key, the signing key comes from the upstream
	// client secret, as Python FastMCP derives it.
	key, err := oauth.DeriveSigningKey(oauth.SigningKeyOptions{UpstreamClientSecret: "upstream-client-secret"})
	if err != nil {
		panic(err)
	}
	fmt.Println(string(key))
	// Output: mDusPzt0pgHJnNoduqor68Llleimv_qHiRQVGK1SM5c=
}

func ExampleSigningKeyOptions() {
	// A passphrase is stretched with PBKDF2; a shorter one than 12
	// characters logs a warning.
	key, err := oauth.DeriveSigningKey(oauth.SigningKeyOptions{
		JWTSigningKey: "a-long-passphrase",
		Logger:        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(string(key))
	// Output: Bizyop4yxFzQe3jyXj-qzRS2spuLPke5ZRxYiNNq2tA=
}

func ExampleDeriveStorageKey() {
	storageKey, err := oauth.DeriveStorageKey([]byte("Bizyop4yxFzQe3jyXj-qzRS2spuLPke5ZRxYiNNq2tA="))
	if err != nil {
		panic(err)
	}
	fmt.Println(storageKey)
	// Output: pD44xuicQEvnU3dLX5OjjJZI4bk1n4ax04PtXc8UtQw=
}

func ExampleStorageDirName() {
	fmt.Println(oauth.StorageDirName("pD44xuicQEvnU3dLX5OjjJZI4bk1n4ax04PtXc8UtQw="))
	// Output: 3b0d65fb8b01
}
