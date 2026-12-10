//go:build !unix

package tokens

func lock(string) (func(), error) { return func() {}, nil }
