//go:build !unix && !windows

package mcp

func alive(int) bool { return false }
