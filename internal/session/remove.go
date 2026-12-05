package session

import (
	"os"
	"path/filepath"
	"time"
)

// DiscardedFile marks a session folder being deleted: List (and so the
// app's lists and Recover) skips it even while the folder can't be removed
// yet. Windows refuses to delete a file another handle has open (a
// background listing reading meta.json, the search indexer, a virus
// scanner), and a discarded recording must not come back as a meeting.
const DiscardedFile = ".discarded"

// MarkDiscarded marks dir as discarded (see DiscardedFile).
func MarkDiscarded(dir string) error {
	return os.WriteFile(filepath.Join(dir, DiscardedFile), nil, 0o644)
}

// IsDiscarded reports whether dir is marked as discarded.
func IsDiscarded(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, DiscardedFile))
	return err == nil
}

// removeTries are RemoveDir's waits between attempts while a file in the
// folder is held open.
var removeTries = []time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 400 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

// DeleteDir marks dir as discarded and deletes it, the marker last: when a
// file in it is held open, what can be deleted is, the marker stays, and
// the error says so (List keeps skipping it). Once: RemoveDir tries again.
func DeleteDir(dir string) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}
	if err := MarkDiscarded(dir); err != nil {
		return os.RemoveAll(dir) // can't mark it: try to delete it anyway
	}
	return deleteMarked(dir)
}

// deleteMarked deletes a marked folder's contents, then its marker and
// the folder, so it stays marked until nothing else is left.
func deleteMarked(dir string) error {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var first error
	for _, e := range ents {
		if e.Name() == DiscardedFile {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	if err := os.Remove(filepath.Join(dir, DiscardedFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// RemoveDir is DeleteDir, trying again for a few seconds while a file in
// the folder is held open. What is still left then stays hidden (List
// skips it) until PurgeDiscarded removes it. The error is the last
// attempt's.
func RemoveDir(dir string) error {
	err := DeleteDir(dir)
	for _, wait := range removeTries {
		if err == nil {
			return nil
		}
		time.Sleep(wait)
		err = DeleteDir(dir)
	}
	return err
}

// PurgeDiscarded removes the session folders still marked as discarded
// (left over when their files were held open until flit quit), and
// returns how many it removed.
func PurgeDiscarded(dataDir string) int {
	entries, err := os.ReadDir(Root(dataDir))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		dir := filepath.Join(Root(dataDir), e.Name())
		if e.IsDir() && IsDiscarded(dir) && deleteMarked(dir) == nil {
			n++
		}
	}
	return n
}
