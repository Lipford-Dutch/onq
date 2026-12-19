package cli

// The tests use the test clock for their history goldens, whatever the
// build tags.
func init() { testClockAllowed = true }
