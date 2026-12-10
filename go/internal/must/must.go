// Package must turns errors that cannot happen into panics.
//
// It is for calls whose error is impossible given their inputs, such as
// marshaling one of this module's own types to JSON or building an AES
// cipher from a key of the right length. Writing an error branch for those
// would leave a statement no test can reach.
package must

// Value returns v, and panics with err when err is not nil.
func Value[T any](v T, err error) T {
	OK(err)
	return v
}

// OK panics with err when err is not nil.
func OK(err error) {
	if err != nil {
		panic(err)
	}
}
