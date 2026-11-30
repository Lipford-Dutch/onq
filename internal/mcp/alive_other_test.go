//go:build !unix

package mcp

func alive(int) bool { return false }
