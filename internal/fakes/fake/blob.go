package fake

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

func OwnBlob(name string) bool {
	sum, err := hex.DecodeString(name)
	return err == nil && len(sum) == sha256.Size || strings.HasPrefix(name, ".upload-")
}
