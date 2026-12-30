package bench

import (
	"fmt"
	"io"
	"os"
)

// ReadLimited reads a whole file and fails when it is larger than maxBytes, so that a wrong path
// to a huge file ends quickly. The error names the path.
func ReadLimited(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if cerr := f.Close(); readErr == nil {
		readErr = cerr
	}
	if readErr != nil {
		return nil, readErr
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxBytes)
	}
	return data, nil
}
