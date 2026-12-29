//go:build !unix && !windows

package cli

import "testing"

func waitGone(*testing.T, int) {}
