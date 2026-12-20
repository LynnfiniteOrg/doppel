package sqlite

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

type pageReader struct {
	file     *os.File
	info     os.FileInfo
	pageSize int
	block    []byte
	start    uint32
	overflow []byte
}

func (d *deltaDB) pages() *pageReader {
	return &pageReader{file: d.file, info: d.info, pageSize: d.pageSize, block: make([]byte, 0, 64<<10)}
}

type rowSpan struct {
	first, last int64
	count       int
	overflow    []overflowChain
}

type overflowChain struct {
	first uint32
	bytes int
}

func sameOverflow(ctx context.Context, a, b *pageReader, chains []overflowChain) bool {
	for _, chain := range chains {
		number := chain.first
		for remaining := chain.bytes; remaining > 0; remaining -= a.pageSize - 4 {
			if number < 2 || ctx.Err() != nil {
				return false
			}
			x := a.overflowPage(number)
			if x == nil || !bytes.Equal(x, b.overflowPage(number)) {
				return false
			}
			number = binary.BigEndian.Uint32(x)
		}
		if number != 0 {
			return false
		}
	}
	return true
}

func (d *pageReader) overflowPage(number uint32) []byte {
	if page := d.cachedPage(number); page != nil {
		return page
	}
	if d.overflow == nil {
		d.overflow = make([]byte, d.pageSize)
	}
	_, err := d.file.ReadAt(d.overflow, int64(number-1)*int64(d.pageSize))
	if err != nil {
		return nil
	}
	return d.overflow
}

const (
	tableInterior = 0x05
	tableLeaf     = 0x0d
)

func (d *pageReader) cachedPage(number uint32) []byte {
	index := int64(number) - int64(d.start)
	if index < 0 || index >= int64(len(d.block)/d.pageSize) {
		return nil
	}
	off := int(index) * d.pageSize
	return d.block[off : off+d.pageSize]
}

func (d *pageReader) page(number, last uint32) []byte {
	if number < 2 || last < number {
		return nil
	}
	if page := d.cachedPage(number); page != nil {
		return page
	}
	n := min(int64(last)-int64(number)+1, int64(cap(d.block)/d.pageSize))
	d.block = d.block[:n*int64(d.pageSize)]
	d.start = number
	if _, err := d.file.ReadAt(d.block, int64(number-1)*int64(d.pageSize)); err != nil {
		d.block = d.block[:0]
		return nil
	}
	return d.block[:d.pageSize]
}

func (d *pageReader) leaves(ctx context.Context, root uint32) ([]uint32, bool) {
	level := []uint32{root}
	seen := make(map[uint32]bool)
	for {
		var next []uint32
		for i, number := range level {
			page := d.page(number, number)
			if ctx.Err() != nil || seen[number] || page == nil {
				return nil, false
			}
			if page[0] == tableLeaf && i == 0 {
				slices.Sort(level)
				return level, true
			}
			if page[0] != tableInterior {
				return nil, false
			}
			seen[number] = true
			n := int(binary.BigEndian.Uint16(page[3:]))
			if n == 0 || 12+2*n > len(page) {
				return nil, false
			}
			for j := range n {
				offset := int(binary.BigEndian.Uint16(page[12+2*j:]))
				if offset < 12+2*n || offset+4 > len(page) {
					return nil, false
				}
				next = append(next, binary.BigEndian.Uint32(page[offset:]))
			}
			next = append(next, binary.BigEndian.Uint32(page[8:]))
		}
		level = next
	}
}

func changedSpans(ctx context.Context, a, b *pageReader, root uint32, text bool) (left, right []rowSpan, ok bool) {
	x, ok := a.leaves(ctx, root)
	if !ok {
		return nil, nil, false
	}
	y, ok := b.leaves(ctx, root)
	if !ok {
		return nil, nil, false
	}
	parts := reserveDeltaParts(len(x))
	if parts == 1 {
		return compareLeaves(ctx, a, b, x, y, text)
	}
	defer extraDeltaWorkers.Add(int32(1 - parts))
	return comparePartitions(ctx, a, b, x, y, text, parts)
}

func comparePartitions(ctx context.Context, a, b *pageReader, x, y []uint32, text bool, parts int) (left, right []rowSpan, ok bool) {
	type result struct {
		left, right []rowSpan
		ok          bool
	}
	var wg sync.WaitGroup
	var spans [3]result
	startX, startY := 0, 0
	for i := range parts {
		endX, endY := len(x), len(y)
		if i+1 < parts {
			split := x[(i+1)*(len(x)/parts)]
			endX, _ = slices.BinarySearch(x, split)
			endY, _ = slices.BinarySearch(y, split)
		}
		xx, yy := x[startX:endX], y[startY:endY]
		startX, startY = endX, endY
		run := func() {
			ax, closeA := a.partition()
			defer closeA()
			by, closeB := b.partition()
			defer closeB()
			r := &spans[i]
			r.left, r.right, r.ok = compareLeaves(ctx, ax, by, xx, yy, text)
		}
		if i+1 < parts {
			wg.Go(run)
		} else {
			run()
		}
	}
	wg.Wait()
	for _, r := range spans[:parts] {
		if !r.ok {
			return nil, nil, false
		}
		left = append(left, r.left...)
		right = append(right, r.right...)
	}
	if len(left)+len(right) > maxChangedSpans+2 {
		return nil, nil, false
	}
	if len(left)+len(right) > maxChangedSpans {
		return compareLeaves(ctx, a, b, x, y, text)
	}
	return left, right, true
}

const maxChangedSpans = 128

var extraDeltaWorkers atomic.Int32

func reserveDeltaParts(pages int) int {
	cpus := runtime.GOMAXPROCS(0)
	limit := min(16, cpus)
	for {
		active := extraDeltaWorkers.Load()
		n := min(2, pages/4096-1, cpus/6, limit-int(active))
		if n <= 0 {
			return 1
		}
		if extraDeltaWorkers.CompareAndSwap(active, active+int32(n)) {
			return 1 + n
		}
	}
}

func (d *pageReader) partition() (*pageReader, func()) {
	r := &pageReader{file: d.file, info: d.info, pageSize: d.pageSize}
	if runtime.GOOS == "windows" {
		r.block = make([]byte, 0, 128<<10)
		if f, err := openRegularReadOnly(d.file.Name()); err == nil {
			if info, err := f.Stat(); err == nil && os.SameFile(info, d.info) {
				r.file = f
				return r, func() { f.Close() }
			}
			f.Close()
		}
	}
	if r.block == nil {
		r.block = make([]byte, 0, 64<<10)
	}
	return r, func() {}
}

func compareLeaves(ctx context.Context, a, b *pageReader, x, y []uint32, text bool) (left, right []rowSpan, ok bool) {
	for len(x)+len(y) > 0 {
		if ctx.Err() != nil || len(left)+len(right) > maxChangedSpans {
			return nil, nil, false
		}
		readA := len(y) == 0 || len(x) > 0 && x[0] <= y[0]
		readB := len(x) == 0 || len(y) > 0 && y[0] <= x[0]
		var p, q []byte
		if readA {
			p = a.page(x[0], x[len(x)-1])
			if p == nil || len(x) > 1 && x[0] == x[1] {
				return nil, nil, false
			}
			x = x[1:]
		}
		if readB {
			q = b.page(y[0], y[len(y)-1])
			if q == nil || len(y) > 1 && y[0] == y[1] {
				return nil, nil, false
			}
			y = y[1:]
		}
		if p != nil {
			span, ok := leafSpan(p, text)
			if !ok {
				return nil, nil, false
			}
			if bytes.Equal(p, q) && sameOverflow(ctx, a, b, span.overflow) {
				continue
			}
			if span.count > 0 {
				left = append(left, span)
			}
		}
		if q != nil {
			span, ok := leafSpan(q, text)
			if !ok {
				return nil, nil, false
			}
			if span.count > 0 {
				right = append(right, span)
			}
		}
	}
	return left, right, true
}

func leafSpan(page []byte, textKey bool) (rowSpan, bool) {
	if len(page) < 512 || page[0] != tableLeaf {
		return rowSpan{}, false
	}
	n := int(binary.BigEndian.Uint16(page[3:]))
	if 8+2*n > len(page) {
		return rowSpan{}, false
	}
	span := rowSpan{count: n}
	for i := range n {
		offset := int(binary.BigEndian.Uint16(page[8+2*i:]))
		if offset < 8+2*n || offset >= len(page) {
			return rowSpan{}, false
		}
		payload, cell := sqliteVarint(page[offset:])
		id, record := sqliteVarint(cell)
		if payload == 0 || payload > 1<<31-1 {
			return rowSpan{}, false
		}
		local := int(payload)
		if local > len(page)-35 {
			minLocal := (len(page)-12)*32/255 - 23
			local = minLocal + (local-minLocal)%(len(page)-4)
			if local > len(page)-35 {
				local = minLocal
			}
			if local+4 > len(record) {
				return rowSpan{}, false
			}
			span.overflow = append(span.overflow, overflowChain{first: binary.BigEndian.Uint32(record[local:]), bytes: int(payload) - local})
		}
		if local > len(record) || textKey && !validTextKey(record[:local]) {
			return rowSpan{}, false
		}
		if i == 0 {
			span.first = int64(id)
		} else if int64(id) <= span.last {
			return rowSpan{}, false
		}
		span.last = int64(id)
	}
	return span, true
}

func validTextKey(record []byte) bool {
	header, types := sqliteVarint(record)
	headerBytes := len(record) - len(types)
	if header > uint64(len(record)) || int(header) <= headerBytes {
		return false
	}
	serial, _ := sqliteVarint(types[:int(header)-headerBytes])
	if serial < 13 || serial%2 == 0 {
		return false
	}
	length := (serial - 13) / 2
	return length <= uint64(len(record))-header && utf8.Valid(record[header:header+length])
}

func sqliteVarint(buf []byte) (uint64, []byte) {
	var v uint64
	for i, b := range buf {
		if i == 8 {
			return v<<8 | uint64(b), buf[9:]
		}
		v = v<<7 | uint64(b&0x7f)
		if b&0x80 == 0 {
			return v, buf[i+1:]
		}
	}
	return 0, nil
}
