package session

import (
	"sync"

	"github.com/motivated2die/flit/internal/transcript"
)

// The speakers' names of every session, as last read from or written to
// speakers.json, by file path. The window shows names on many pages and
// rebuilds the page on every frame; reading and decrypting the file each
// time cost about 80 µs a session (docs/research/window-rendering.md).
//
// saveNames is the only writer of speakers.json, and it updates the entry
// for every Session value pointing at that folder (jobs load their own).
// The generation guards against a read that started before a write
// storing what it read after it.
var names struct {
	sync.Mutex
	byPath map[string]transcript.Names
	gen    uint64
}

// cachedNames is the kept copy for path (not to be changed).
func cachedNames(path string) (transcript.Names, bool) {
	names.Lock()
	defer names.Unlock()
	n, ok := names.byPath[path]
	return n, ok
}

// namesGeneration is the generation a read starts in.
func namesGeneration() uint64 {
	names.Lock()
	defer names.Unlock()
	return names.gen
}

// keepNames remembers n for path, unless something was forgotten since
// generation gen (a write may have overtaken the read).
func keepNames(path string, n transcript.Names, gen uint64) {
	names.Lock()
	defer names.Unlock()
	if gen != names.gen {
		return
	}
	if names.byPath == nil {
		names.byPath = map[string]transcript.Names{}
	}
	names.byPath[path] = n
}

// forgetNames drops path's kept copy and returns the new generation.
func forgetNames(path string) uint64 {
	names.Lock()
	defer names.Unlock()
	delete(names.byPath, path)
	names.gen++
	return names.gen
}

// ForgetNames drops every kept copy: the data folder's sessions were
// reloaded or replaced (an archive imported), or the vault closed.
func ForgetNames() {
	names.Lock()
	defer names.Unlock()
	clear(names.byPath)
	names.gen++
}
