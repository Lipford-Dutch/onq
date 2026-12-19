package tokens

import (
	"os"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

func fileID(path string, _ os.FileInfo) any { return winutil.FileID(path) }
