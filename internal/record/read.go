package record

import (
	"bufio"
	"sync"
	"sync/atomic"
)

const (
	readWorkers    = 8
	readBatchBytes = 128 << 10
	readBatchLines = 256
)

type lineBatch struct {
	first int
	data  []byte
	ends  []int
	calls []Call
	err   error
}

func (b *lineBatch) add(line []byte) {
	b.data = append(b.data, line...)
	b.ends = append(b.ends, len(b.data))
}

func (b *lineBatch) full() bool {
	return len(b.ends) >= readBatchLines || len(b.data) >= readBatchBytes
}

func (b *lineBatch) decode(entries map[int]largeLine) {
	b.calls = make([]Call, 0, len(b.ends))
	start := 0
	for i, end := range b.ends {
		c, err := decodeLine(b.data[start:end], b.first+i+1, entries)
		if err != nil {
			b.calls, b.err = nil, err
			break
		}
		b.calls = append(b.calls, c)
		start = end
	}
	b.data, b.ends = nil, nil
}

func decodeLines(sc *bufio.Scanner, entries map[int]largeLine, workers int) ([]Call, error) {
	var (
		batches []*lineBatch
		work    chan *lineBatch
		wg      sync.WaitGroup
		failed  atomic.Bool
	)
	dispatch := func(b *lineBatch) {
		batches = append(batches, b)
		if workers < 2 {
			if b.decode(entries); b.err != nil {
				failed.Store(true)
			}
			return
		}
		if work == nil {
			work = make(chan *lineBatch, workers)
			for range workers {
				wg.Go(func() {
					for b := range work {
						if b.decode(entries); b.err != nil {
							failed.Store(true)
						}
					}
				})
			}
		}
		work <- b
	}
	cur := &lineBatch{}
	lines := 0
	for !failed.Load() && sc.Scan() {
		cur.add(sc.Bytes())
		lines++
		if cur.full() {
			dispatch(cur)
			cur = &lineBatch{first: lines}
		}
	}
	scanErr := sc.Err()
	if len(cur.ends) > 0 {
		batches = append(batches, cur)
		cur.decode(entries)
	}
	if work != nil {
		close(work)
		wg.Wait()
	}
	var calls []Call
	if lines > 0 {
		calls = make([]Call, 0, lines)
	}
	for _, b := range batches {
		if b.err != nil {
			return nil, b.err
		}
		calls = append(calls, b.calls...)
	}
	return calls, scanErr
}
