//go:build onq_test_clock

package cli

// Built with -tags onq_test_clock, as scripts/accept.sh builds the binary
// for its history goldens: ONQ_TEST_CLOCK is honored.
func init() { testClockAllowed = true }
