package tokens

import "github.com/Lipford-Dutch/onq/internal/winutil"

func lock(path string) (func(), error) { return winutil.LockSibling(path) }
