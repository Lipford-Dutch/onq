//go:build !unix && !windows

package tokens

func lock(string) (func(), error) { return func() {}, nil }
