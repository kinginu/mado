package pmtiles

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"
)

// ExtractOptions describes a bbox and zoom range cut out of a source archive.
type ExtractOptions struct {
	Source   string     // http(s) URL or local path
	BBox     [4]float64 // minLon, minLat, maxLon, maxLat
	MinZoom  uint8
	MaxZoom  uint8 // clamped to the source's max zoom
	Output   string
	DryRun   bool  // plan and size only; nothing is written and no tile data is read
	MaxBytes int64 // refuse with *TooLargeError when the planned archive is larger; 0 = no cap

	// Progress reports tile data bytes written so far out of the total. Calls are
	// serialized; it may be nil.
	Progress   func(done, total int64)
	HTTPClient *http.Client // nil: a client with connect and header timeouts
	UserAgent  string

	dirs dirParams
	// retry tuning for tests; zero values give the defaults
	backoff  time.Duration
	attempts int
}

// ExtractResult summarizes an extract (or the plan of a dry run).
type ExtractResult struct {
	Tiles        uint64 // addressed tiles
	Entries      uint64 // tile entries after run-length encoding
	TileContents uint64 // distinct tile blobs
	Bytes        int64  // archive size
	Requests     int    // range reads made, including retries
	Transferred  int64  // bytes read from the source
	Header       Header // header of the new archive
}

// TooLargeError reports a planned archive above ExtractOptions.MaxBytes.
type TooLargeError struct {
	Planned, Max int64
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("pmtiles: extract would be %d bytes, above the %d-byte limit", e.Planned, e.Max)
}

const (
	fetchWorkers   = 4
	overfetchRatio = 0.05     // extra bytes allowed when merging nearby ranges
	maxRequestLen  = 64 << 20 // bigger merged ranges are split, for parallelism and retries
)

// Extract copies the tiles of opts.Source that share area with opts.BBox at zooms
// MinZoom..MaxZoom into a new clustered archive at opts.Output. It writes
// Output+".part" and renames it on success; on any failure no file is left behind.
func Extract(ctx context.Context, opts ExtractOptions) (res ExtractResult, err error) {
	b := opts.BBox
	if !(b[0] <= b[2] && b[1] <= b[3]) || math.IsNaN(b[0]+b[1]+b[2]+b[3]) {
		return res, fmt.Errorf("pmtiles: bad bbox %v", b)
	}
	if opts.MinZoom > opts.MaxZoom {
		return res, fmt.Errorf("pmtiles: min zoom %d above max zoom %d", opts.MinZoom, opts.MaxZoom)
	}
	if opts.Output == "" && !opts.DryRun {
		return res, errors.New("pmtiles: no output path")
	}
	raw, err := openSource(opts)
	if err != nil {
		return res, err
	}
	defer raw.Close()
	src := &countingSource{src: raw, backoff: opts.backoff, attempts: opts.attempts}
	if src.backoff <= 0 {
		src.backoff = 500 * time.Millisecond
	}
	if src.attempts <= 0 {
		src.attempts = 3
	}
	defer func() {
		res.Requests = int(src.requests.Load())
		res.Transferred = src.bytes.Load()
	}()

	// The header and the root directory sit in the first 16 KiB, often with the metadata.
	var head []byte
	err = src.fetch(ctx, 0, rootFetchLen, func(r io.Reader) (err error) {
		head, err = io.ReadAll(r)
		return err
	})
	if err != nil {
		return res, err
	}
	h, err := decodeHeader(head)
	if err != nil {
		return res, err
	}
	if err := checkInternalCompression(h.InternalCompression); err != nil {
		return res, err
	}
	readSection := func(off, n uint64) ([]byte, error) {
		if off+n <= uint64(len(head)) {
			return head[off : off+n], nil
		}
		buf := make([]byte, n)
		err := src.fetch(ctx, int64(off), int64(n), func(r io.Reader) error {
			_, err := io.ReadFull(r, buf)
			return err
		})
		return buf, err
	}
	rootRaw, err := readSection(h.RootOffset, h.RootLength)
	if err != nil {
		return res, err
	}
	if rootRaw, err = decompress(h.InternalCompression, rootRaw); err != nil {
		return res, err
	}
	root, err := decodeDirectory(rootRaw)
	if err != nil {
		return res, fmt.Errorf("root directory: %w", err)
	}
	err = extractPlan(ctx, src, h, root, readSection, opts, &res)
	return res, err
}

// extractPlan does everything after the root directory is known.
func extractPlan(ctx context.Context, src *countingSource, h Header, root []Entry,
	readSection func(off, n uint64) ([]byte, error), opts ExtractOptions, res *ExtractResult) error {
	bbox := [4]float64{
		max(opts.BBox[0], h.MinLon), max(opts.BBox[1], h.MinLat),
		min(opts.BBox[2], h.MaxLon), min(opts.BBox[3], h.MaxLat),
	}
	if bbox[0] > bbox[2] || bbox[1] > bbox[3] {
		return fmt.Errorf("pmtiles: bbox %v is outside the source bounds %v", opts.BBox, h.Bounds())
	}
	minZ, maxZ := max(opts.MinZoom, h.MinZoom), min(opts.MaxZoom, h.MaxZoom)
	if minZ > maxZ {
		return fmt.Errorf("pmtiles: zooms %d-%d are outside the source's %d-%d", opts.MinZoom, opts.MaxZoom, h.MinZoom, h.MaxZoom)
	}
	want := coverBBox(bbox, minZ, maxZ)

	entries, err := collectEntries(ctx, src, h, root, want)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("pmtiles: the source has no tiles in bbox %v at zooms %d-%d", bbox, minZ, maxZ)
	}
	copies, dataLen := relayout(entries)

	meta, err := readSection(h.MetadataOffset, h.MetadataLength)
	if err != nil {
		return err
	}
	nh := Header{
		InternalCompression: h.InternalCompression,
		TileCompression:     h.TileCompression,
		TileType:            h.TileType,
		TileContents:        uint64(len(copies)),
	}
	setBounds(&nh, bbox, h.CenterZoom)
	lay, err := buildLayout(nh, entries, meta, dataLen, opts.dirs)
	if err != nil {
		return err
	}
	res.Header = lay.header
	res.Tiles, res.Entries, res.TileContents = lay.header.AddressedTiles, lay.header.TileEntries, lay.header.TileContents
	res.Bytes = int64(len(lay.head)) + int64(dataLen)
	if opts.MaxBytes > 0 && res.Bytes > opts.MaxBytes {
		return &TooLargeError{Planned: res.Bytes, Max: opts.MaxBytes}
	}
	if opts.DryRun {
		return nil
	}
	return writeExtract(ctx, src, h, lay, copies, dataLen, opts)
}

// leafTask is a leaf directory to fetch; hi bounds the ids it can hold.
type leafTask struct {
	off uint64 // in the source file
	len uint32
	hi  uint64
}

// collectEntries returns the source's tile entries clipped to want, sorted by id,
// fetching only the leaf directories whose id span meets want.
func collectEntries(ctx context.Context, src *countingSource, h Header, root []Entry, want idSet) ([]Entry, error) {
	var mu sync.Mutex
	var out []Entry
	var pending []leafTask
	visit := func(dir []Entry, hi uint64) {
		for i, e := range dir {
			end := hi
			if i+1 < len(dir) {
				end = dir[i+1].TileID
			}
			if e.RunLength == 0 {
				if want.overlaps(e.TileID, end) {
					pending = append(pending, leafTask{h.LeafDirsOffset + e.Offset, e.Length, end})
				}
				continue
			}
			want.clip(e.TileID, e.TileID+uint64(e.RunLength), func(lo, hi uint64) {
				out = append(out, Entry{TileID: lo, Offset: e.Offset, Length: e.Length, RunLength: uint32(hi - lo)})
			})
		}
	}
	visit(root, math.MaxUint64)
	for depth := 1; len(pending) > 0; depth++ {
		if depth >= maxDirDepth {
			return nil, fmt.Errorf("pmtiles: source directories nested deeper than %d levels", maxDirDepth)
		}
		tasks := pending
		pending = nil
		items := make([]copyItem, len(tasks))
		for i, t := range tasks {
			items[i] = copyItem{src: t.off, len: t.len, dst: uint64(i)}
		}
		err := fetchItems(ctx, src, items, func(it copyItem, b []byte) error {
			raw, err := decompress(h.InternalCompression, b)
			if err != nil {
				return err
			}
			dir, err := decodeDirectory(raw)
			if err != nil {
				return fmt.Errorf("leaf directory at %d: %w", it.src, err)
			}
			mu.Lock()
			visit(dir, tasks[it.dst].hi)
			mu.Unlock()
			return nil
		}, nil)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return cmp.Compare(a.TileID, b.TileID) })
	return out, nil
}

// copyItem moves one blob of len bytes from source offset src to dst.
type copyItem struct {
	src, dst uint64
	len      uint32
}

// relayout rewrites entries' offsets to a new tile data section laid out in order of
// first use by tile id, one copy per distinct source blob. It returns the copies,
// sorted by source offset, and the new section's length.
func relayout(entries []Entry) ([]copyItem, uint64) {
	// Sorting indices rather than entries keeps the extra memory at 8 bytes per entry.
	idx := make([]uint32, len(entries))
	for i := range idx {
		idx[i] = uint32(i)
	}
	slices.SortFunc(idx, func(a, b uint32) int {
		ea, eb := &entries[a], &entries[b]
		if c := cmp.Compare(ea.Offset, eb.Offset); c != 0 {
			return c
		}
		if c := cmp.Compare(ea.Length, eb.Length); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	group := make([]uint32, len(entries))
	var firsts []uint32 // first entry index of each blob, in source offset order
	for i, k := range idx {
		if i == 0 || entries[k].Offset != entries[idx[i-1]].Offset || entries[k].Length != entries[idx[i-1]].Length {
			firsts = append(firsts, k)
		}
		group[k] = uint32(len(firsts) - 1)
	}
	idx = nil
	copies := make([]copyItem, len(firsts))
	order := make([]uint32, len(firsts))
	for g, k := range firsts {
		copies[g] = copyItem{src: entries[k].Offset, len: entries[k].Length}
		order[g] = uint32(g)
	}
	slices.SortFunc(order, func(a, b uint32) int { return cmp.Compare(firsts[a], firsts[b]) })
	var next uint64
	for _, g := range order {
		copies[g].dst = next
		next += uint64(copies[g].len)
	}
	for i := range entries {
		entries[i].Offset = copies[group[i]].dst
	}
	return copies, next
}

// request is one merged range read serving several items.
type request struct {
	off, end uint64
	items    []copyItem
}

// mergeItems groups items (sorted by src) into range requests, closing the
// smallest gaps first while the bytes skipped stay within overfetchRatio.
func mergeItems(items []copyItem) []request {
	if len(items) == 0 {
		return nil
	}
	var total uint64
	type gap struct {
		at   int
		size uint64
	}
	var gaps []gap
	for i, it := range items {
		total += uint64(it.len)
		if i > 0 {
			prevEnd := items[i-1].src + uint64(items[i-1].len)
			if it.src >= prevEnd {
				gaps = append(gaps, gap{i, it.src - prevEnd})
			}
		}
	}
	slices.SortStableFunc(gaps, func(a, b gap) int { return cmp.Compare(a.size, b.size) })
	join := make([]bool, len(items))
	budget := uint64(float64(total) * overfetchRatio)
	var spent uint64
	for _, g := range gaps {
		if g.size > 0 && spent+g.size > budget {
			break
		}
		spent += g.size
		join[g.at] = true
	}
	var reqs []request
	start := 0
	for i := 1; i <= len(items); i++ {
		if i < len(items) && join[i] && items[i].src+uint64(items[i].len)-items[start].src <= maxRequestLen {
			continue
		}
		last := items[i-1]
		reqs = append(reqs, request{off: items[start].src, end: last.src + uint64(last.len), items: items[start:i]})
		start = i
	}
	return reqs
}

// fetchItems reads every item with merged range requests on a few workers and calls
// handle with each item's bytes. onDone, when set, gets each handled item's length;
// a retried request first reports the negative of what its failed attempt counted.
func fetchItems(ctx context.Context, src *countingSource, items []copyItem,
	handle func(copyItem, []byte) error, onDone func(n int64)) error {
	slices.SortFunc(items, func(a, b copyItem) int { return cmp.Compare(a.src, b.src) })
	reqs := mergeItems(items)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan request)
	var wg sync.WaitGroup
	var once sync.Once
	var firstErr error
	for range min(fetchWorkers, len(reqs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf []byte
			for rq := range jobs {
				var done int64
				err := src.fetch(ctx, int64(rq.off), int64(rq.end-rq.off), func(r io.Reader) error {
					// A retry starts over, so take back what the failed attempt reported.
					if done != 0 {
						onDone(-done)
						done = 0
					}
					pos := rq.off
					for _, it := range rq.items {
						if it.src < pos {
							return permanentError{fmt.Errorf("pmtiles: overlapping source blobs at %d", it.src)}
						}
						if _, err := io.CopyN(io.Discard, r, int64(it.src-pos)); err != nil {
							return unexpectedEOF(err)
						}
						if cap(buf) < int(it.len) {
							buf = make([]byte, it.len)
						}
						b := buf[:it.len]
						if _, err := io.ReadFull(r, b); err != nil {
							return unexpectedEOF(err)
						}
						pos = it.src + uint64(it.len)
						if err := handle(it, b); err != nil {
							return permanentError{err}
						}
						if onDone != nil {
							done += int64(it.len)
							onDone(int64(it.len))
						}
						if err := ctx.Err(); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					once.Do(func() { firstErr = err; cancel() })
				}
			}
		}()
	}
feed:
	for _, rq := range reqs {
		select {
		case jobs <- rq:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

// unexpectedEOF turns a short body into a retryable error.
func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// writeExtract writes the archive to Output+".part", fills in tile data and renames.
func writeExtract(ctx context.Context, src *countingSource, h Header, lay *layout,
	copies []copyItem, dataLen uint64, opts ExtractOptions) (err error) {
	part := opts.Output + ".part"
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(part)
		}
	}()
	if _, err = f.Write(lay.head); err != nil {
		return err
	}
	base := int64(len(lay.head))
	if err = f.Truncate(base + int64(dataLen)); err != nil {
		return err
	}
	var progMu sync.Mutex
	var done int64
	onDone := func(n int64) {
		progMu.Lock()
		defer progMu.Unlock()
		done += n
		if opts.Progress != nil {
			opts.Progress(done, int64(dataLen))
		}
	}
	for i := range copies {
		copies[i].src += h.TileDataOffset
	}
	err = fetchItems(ctx, src, copies, func(it copyItem, b []byte) error {
		_, err := f.WriteAt(b, base+int64(it.dst))
		return err
	}, onDone)
	if err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		os.Remove(part)
		return err
	}
	if err = os.Rename(part, opts.Output); err != nil {
		os.Remove(part)
		return err
	}
	return nil
}
