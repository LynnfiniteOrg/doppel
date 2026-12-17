package engine

import (
	"context"
	"io"
	"os"
	"strings"
)

type readyLog struct {
	file   *os.File
	tail   string
	marker string
}

func (l *readyLog) matches(ctx context.Context) (bool, error) {
	buf := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := l.file.Read(buf)
		text := l.tail + string(buf[:n])
		if strings.Contains(text, l.marker) {
			return true, nil
		}
		keep := min(len(text), len(l.marker)-1)
		l.tail = text[len(text)-keep:]
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}
