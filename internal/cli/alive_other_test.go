//go:build !unix

package cli

import "testing"

func waitGone(*testing.T, int) {}
