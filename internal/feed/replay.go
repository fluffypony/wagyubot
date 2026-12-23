package feed

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// ReadFile streams a recording, one JSON object per line, gzip compressed. A
// recording that was cut off in the middle is read up to the cut.
func ReadFile(path string, each func(Raw) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	in := bufio.NewReaderSize(z, 1<<20)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		var r Raw
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if err := each(r); err != nil {
			return err
		}
	}
}
