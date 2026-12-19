//go:build !windows

package wfiles

import "os"

func rename(from, to string) error { return os.Rename(from, to) }
