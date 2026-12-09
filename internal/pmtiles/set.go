package pmtiles

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Set serves tiles from the *.pmtiles files of a directory, taking each tile from the
// most detailed archive that has it. Its methods are safe for concurrent use.
type Set struct {
	dir      string
	reloadMu sync.Mutex // one Reload at a time

	mu      sync.RWMutex
	members []*member // by max zoom, deepest first
}

type member struct {
	name    string
	a       *Archive
	h       Header
	size    int64
	modTime time.Time
}

// Coverage describes one archive of a Set.
type Coverage struct {
	Name             string
	MinZoom, MaxZoom uint8
	Bounds           [4]float64 // minLon, minLat, maxLon, maxLat
	Size             int64
}

// SkippedFile is a file Reload could not open.
type SkippedFile struct {
	Name string
	Err  error
}

// SetTile is a tile found in a Set, with what an HTTP layer needs to serve it.
type SetTile struct {
	Data        []byte
	Compression Compression // of Data, see Compression.ContentEncoding
	Type        TileType
	Archive     string // file name it came from
}

// OpenSet scans dir; files that fail to open are skipped and reported.
func OpenSet(dir string) (*Set, []SkippedFile, error) {
	s := &Set{dir: dir}
	skipped, err := s.Reload()
	if err != nil {
		return nil, nil, err
	}
	return s, skipped, nil
}

// Reload rescans the directory: new and changed files are opened, removed ones
// closed. Only names ending in .pmtiles count, so files being written under a
// temporary name are ignored. Files that fail to open are skipped and reported.
func (s *Set) Reload() ([]SkippedFile, error) {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	des, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	old := map[string]*member{}
	for _, m := range s.members {
		old[m.name] = m
	}
	s.mu.RUnlock()

	var next []*member
	var skipped []SkippedFile
	keep := map[*member]bool{}
	for _, de := range des {
		name := de.Name()
		if !strings.HasSuffix(name, ".pmtiles") || de.IsDir() {
			continue
		}
		info, err := de.Info()
		if err != nil {
			skipped = append(skipped, SkippedFile{name, err})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if m := old[name]; m != nil && m.size == info.Size() && m.modTime.Equal(info.ModTime()) {
			next = append(next, m)
			keep[m] = true
			continue
		}
		a, err := Open(filepath.Join(s.dir, name))
		if err != nil {
			skipped = append(skipped, SkippedFile{name, err})
			continue
		}
		next = append(next, &member{name: name, a: a, h: a.Header(), size: info.Size(), modTime: info.ModTime()})
	}
	slices.SortFunc(next, func(a, b *member) int {
		if c := cmp.Compare(b.h.MaxZoom, a.h.MaxZoom); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})

	s.mu.Lock()
	// Holding the write lock means no Tile call is still reading an archive we close.
	for _, m := range s.members {
		if !keep[m] {
			m.a.Close()
		}
	}
	s.members = next
	s.mu.Unlock()
	return skipped, nil
}

// Tile returns z/x/y from the deepest archive whose zoom range and bounds cover it
// and which holds it. ok is false when none does. A read error of one archive is
// returned only when no other archive has the tile.
func (s *Set) Tile(z uint8, x, y uint32) (t SetTile, ok bool, err error) {
	if z > maxZoom || uint64(x) >= 1<<z || uint64(y) >= 1<<z {
		return t, false, nil
	}
	tb := TileBounds(z, x, y)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.members {
		if z < m.h.MinZoom || z > m.h.MaxZoom || !intersects(tb, m.h.Bounds()) {
			continue
		}
		data, found, rerr := m.a.Tile(z, x, y)
		if rerr != nil {
			if err == nil {
				err = fmt.Errorf("pmtiles: %s: %w", m.name, rerr)
			}
			continue
		}
		if found {
			return SetTile{Data: data, Compression: m.h.TileCompression, Type: m.h.TileType, Archive: m.name}, true, nil
		}
	}
	return t, false, err
}

// Coverage lists the open archives, deepest first.
func (s *Set) Coverage() []Coverage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Coverage, len(s.members))
	for i, m := range s.members {
		out[i] = Coverage{Name: m.name, MinZoom: m.h.MinZoom, MaxZoom: m.h.MaxZoom, Bounds: m.h.Bounds(), Size: m.size}
	}
	return out
}

// MaxZoom is the deepest zoom any archive holds, 0 for an empty set.
func (s *Set) MaxZoom() uint8 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.members) == 0 {
		return 0
	}
	return s.members[0].h.MaxZoom
}

// Close closes every archive; the Set is empty afterwards.
func (s *Set) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.members {
		m.a.Close()
	}
	s.members = nil
	return nil
}
