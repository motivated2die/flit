package session

import (
	"os"
	"sync"
	"time"

	"github.com/motivated2die/flit/internal/transcript"
	"github.com/motivated2die/flit/internal/vault"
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
	byPath map[string]keptNames
	gen    uint64
}

// keptNames are a file's names and its stamp when they were read or
// written (RevalidateNames drops them when the file changed since).
type keptNames struct {
	n     transcript.Names
	stamp fileStamp
	vault vaultCheck
}

// vaultCheck is whether bytes were read with a vault, and the registry's
// generation then: they are served from memory only while a vault is
// still registered for the file (fail closed, as reading would), which
// needs a look at the registry only after a registration changed.
type vaultCheck struct {
	needed bool
	gen    uint64
}

func vaultCheckFor(path string) vaultCheck {
	gen := vault.RegistrationGeneration()
	return vaultCheck{vault.ForPath(path) != nil, gen}
}

// ok reports whether bytes kept for path may be served now.
func (c vaultCheck) ok(path string) bool {
	return !c.needed || c.gen == vault.RegistrationGeneration() || vault.ForPath(path) != nil
}

// fileStamp is a file's modification time and size (zero: no file).
type fileStamp struct {
	mod  time.Time
	size int64
}

// stampOf is path's stamp now.
func stampOf(path string) fileStamp {
	st, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{st.ModTime(), st.Size()}
}

// cachedNames is the kept copy for path (not to be changed).
func cachedNames(path string) (transcript.Names, bool) {
	names.Lock()
	defer names.Unlock()
	k, ok := names.byPath[path]
	if ok && !k.vault.ok(path) {
		return transcript.Names{}, false // locked: fail closed, as reading would
	}
	return k.n, ok
}

// NamesGeneration changes whenever any session's kept names may have
// changed (written, forgotten, found changed on disk): what is worked out
// from names can be kept while it is unchanged.
func NamesGeneration() uint64 { return namesGeneration() }

// namesGeneration is the generation a read starts in.
func namesGeneration() uint64 {
	names.Lock()
	defer names.Unlock()
	return names.gen
}

// keepNames remembers n for path as of stamp, unless something was
// forgotten since generation gen (a write may have overtaken the read).
func keepNames(path string, n transcript.Names, stamp fileStamp, gen uint64) {
	names.Lock()
	defer names.Unlock()
	if gen != names.gen {
		return
	}
	if names.byPath == nil {
		names.byPath = map[string]keptNames{}
	}
	names.byPath[path] = keptNames{n, stamp, vaultCheckFor(path)}
}

// forgetNames drops path's kept copy and returns the new generation.
func forgetNames(path string) uint64 {
	names.Lock()
	defer names.Unlock()
	delete(names.byPath, path)
	names.gen++
	return names.gen
}

// RevalidateNames drops the names of files that changed since they were
// read or written other than through saveNames (an archive imported, a
// folder restored): one stat a session, when the app reloads its list.
func RevalidateNames() {
	names.Lock()
	paths := make([]string, 0, len(names.byPath))
	stamps := make([]fileStamp, 0, len(names.byPath))
	for p, k := range names.byPath {
		paths, stamps = append(paths, p), append(stamps, k.stamp)
	}
	names.Unlock()
	for i, p := range paths {
		if stampOf(p) != stamps[i] {
			forgetNames(p)
		}
	}
}

// Forget drops everything this package keeps of the data folder's files
// (speakers' names, meta files): the vault closed, so nothing decrypted
// outlives it, or the folder was replaced.
func Forget() {
	names.Lock()
	clear(names.byPath)
	names.gen++
	names.Unlock()
	metas.Lock()
	clear(metas.byPath)
	metas.Unlock()
}

// The meta files' decrypted bytes, by path, as of their stamp: the app
// reloads its list of sessions when the window opens and on navigating,
// and reading and decrypting every meta.json each time cost about 80 µs a
// session; a stat is enough to know it is unchanged. Each Load still
// parses the bytes into a fresh Meta.
var metas struct {
	sync.Mutex
	byPath map[string]keptMeta
}

type keptMeta struct {
	b     []byte
	stamp fileStamp
	vault vaultCheck
}

// readMeta reads path's bytes, from what is kept while the file's stamp is
// unchanged.
func readMeta(path string) ([]byte, error) {
	stamp := stampOf(path) // before reading: a change after it shows as a new stamp
	metas.Lock()
	k, ok := metas.byPath[path]
	metas.Unlock()
	if ok && stamp != (fileStamp{}) && k.stamp == stamp && k.vault.ok(path) {
		return k.b, nil
	}
	b, err := vault.ReadFile(path)
	if err != nil {
		return nil, err
	}
	metas.Lock()
	if metas.byPath == nil {
		metas.byPath = map[string]keptMeta{}
	}
	metas.byPath[path] = keptMeta{b, stamp, vaultCheckFor(path)}
	metas.Unlock()
	return b, nil
}
