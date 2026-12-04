package speakerid

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/vault"
)

const (
	// PeopleFile is the filename under the app data directory holding known
	// people and their voiceprints.
	PeopleFile = "people.json"

	// DefaultMaxFingerprintsPerPerson caps stored voiceprints per person.
	DefaultMaxFingerprintsPerPerson = 16

	// DefaultNovelThreshold is the cosine similarity below which a new
	// confirmed session embedding is considered acoustically distinct enough
	// to store as an additional fingerprint for that person.
	DefaultNovelThreshold = 0.78
)

var (
	ErrPersonNotFound = errors.New("person not found")
	ErrEmptyName      = errors.New("person name cannot be empty")
	ErrDuplicateName  = errors.New("a person with that name already exists")
	ErrInvalidVector  = errors.New("invalid speaker embedding vector")
)

// Fingerprint is one stored speaker voiceprint vector (no audio).
type Fingerprint struct {
	ID         string    `json:"id"`
	ModelID    string    `json:"modelId"`
	Vector     []float32 `json:"vector"`
	SessionID  string    `json:"sessionId,omitempty"`
	Track      string    `json:"track,omitempty"`      // "me" or "them"
	Speaker    int       `json:"speaker,omitempty"`    // 0 if undiarized
	DeviceHint string    `json:"deviceHint,omitempty"` // optional capture device label
	CreatedAt  time.Time `json:"createdAt"`
	SpeechSec  float64   `json:"speechSec,omitempty"`
	Purity     float64   `json:"purity,omitempty"`
}

// Person is a known speaker across meetings, identified by stable ID and
// case-insensitively unique Name.
type Person struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	IsMe         bool          `json:"isMe,omitempty"`
	CreatedAt    time.Time     `json:"createdAt"`
	UpdatedAt    time.Time     `json:"updatedAt"`
	Fingerprints []Fingerprint `json:"fingerprints,omitempty"`
}

// Library holds all known people and their voiceprints.
type Library struct {
	Version int      `json:"version"`
	People  []Person `json:"people"`
	rev     uint64   // counts changes made through its methods (Rev)
}

// Rev changes whenever the library is changed through its methods: what
// is worked out from it (names shown on every frame) can be kept while
// Rev is the same.
func (l *Library) Rev() uint64 { return l.rev }

// NewLibrary returns an empty Library at the current schema version.
func NewLibrary() *Library {
	return &Library{Version: 1}
}

// LoadLibrary reads people.json from path. Missing files yield an empty
// Library; corrupt files are preserved alongside a timestamped backup and
// returned with an error.
func LoadLibrary(path string) (*Library, error) {
	b, err := vault.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return NewLibrary(), nil
	}
	if err != nil {
		return NewLibrary(), err
	}
	lib := NewLibrary()
	if err := json.Unmarshal(b, lib); err != nil {
		backup := path + ".broken-" + time.Now().Format("20060102-150405") + ".json"
		_ = os.Rename(path, backup)
		return NewLibrary(), fmt.Errorf("%s unreadable (%v), kept as %s", filepath.Base(path), err, filepath.Base(backup))
	}
	if lib.Version == 0 {
		lib.Version = 1
	}
	return lib, nil
}

// Save writes lib atomically to path.
func (l *Library) Save(path string) error {
	if l.Version == 0 {
		l.Version = 1
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return vault.WriteFileAtomic(path, append(b, '\n'))
}

// ByID returns the Person with id, or nil.
func (l *Library) ByID(id string) *Person {
	for i := range l.People {
		if l.People[i].ID == id {
			return &l.People[i]
		}
	}
	return nil
}

// ByName returns the Person whose trimmed name matches case-insensitively, or nil.
func (l *Library) ByName(name string) *Person {
	want := normalizeName(name)
	if want == "" {
		return nil
	}
	for i := range l.People {
		if strings.EqualFold(normalizeName(l.People[i].Name), want) {
			return &l.People[i]
		}
	}
	return nil
}

// AddPerson creates a new Person with a unique ID and unique Name.
func (l *Library) AddPerson(name string, isMe bool) (*Person, error) {
	l.rev++
	clean := normalizeName(name)
	if clean == "" {
		return nil, ErrEmptyName
	}
	if l.ByName(clean) != nil {
		return nil, ErrDuplicateName
	}
	now := time.Now().UTC()
	p := Person{
		ID:        newID(),
		Name:      clean,
		IsMe:      isMe,
		CreatedAt: now,
		UpdatedAt: now,
	}
	l.People = append(l.People, p)
	return &l.People[len(l.People)-1], nil
}

// EnsurePerson returns the existing person matching name (case-insensitively)
// or creates a new one.
func (l *Library) EnsurePerson(name string, isMe bool) (*Person, bool, error) {
	if existing := l.ByName(name); existing != nil {
		return existing, false, nil
	}
	p, err := l.AddPerson(name, isMe)
	return p, err == nil, err
}

// RenamePerson updates a person's unique name while preserving their ID and
// fingerprints.
func (l *Library) RenamePerson(id, newName string) error {
	l.rev++
	clean := normalizeName(newName)
	if clean == "" {
		return ErrEmptyName
	}
	p := l.ByID(id)
	if p == nil {
		return ErrPersonNotFound
	}
	if other := l.ByName(clean); other != nil && other.ID != id {
		return ErrDuplicateName
	}
	p.Name = clean
	p.UpdatedAt = time.Now().UTC()
	return nil
}

// DeletePerson removes a person and all their fingerprints by ID.
func (l *Library) DeletePerson(id string) bool {
	l.rev++
	for i := range l.People {
		if l.People[i].ID == id {
			l.People = slices.Delete(l.People, i, i+1)
			return true
		}
	}
	return false
}

// DeleteFingerprint removes one fingerprint from personID.
func (l *Library) DeleteFingerprint(personID, fpID string) bool {
	l.rev++
	p := l.ByID(personID)
	if p == nil {
		return false
	}
	for i := range p.Fingerprints {
		if p.Fingerprints[i].ID == fpID {
			p.Fingerprints = slices.Delete(p.Fingerprints, i, i+1)
			p.UpdatedAt = time.Now().UTC()
			return true
		}
	}
	return false
}

// RemoveBySlot deletes any fingerprint enrolled from the exact
// (sessionID, track, speaker) slot across all people. Used when a user
// reassigns a speaker in a meeting to a different person.
func (l *Library) RemoveBySlot(sessionID, track string, speaker int) int {
	l.rev++
	if sessionID == "" {
		return 0
	}
	removed := 0
	now := time.Now().UTC()
	for pi := range l.People {
		p := &l.People[pi]
		kept := p.Fingerprints[:0]
		changed := false
		for _, fp := range p.Fingerprints {
			if fp.SessionID == sessionID && fp.Track == track && fp.Speaker == speaker {
				removed++
				changed = true
				continue
			}
			kept = append(kept, fp)
		}
		if changed {
			p.Fingerprints = kept
			p.UpdatedAt = now
		}
	}
	return removed
}

// UnlinkSession clears SessionID from any fingerprint referencing sessionID
// while preserving the fingerprint vectors themselves.
func (l *Library) UnlinkSession(sessionID string) int {
	l.rev++
	if sessionID == "" {
		return 0
	}
	updated := 0
	for pi := range l.People {
		for fi := range l.People[pi].Fingerprints {
			if l.People[pi].Fingerprints[fi].SessionID == sessionID {
				l.People[pi].Fingerprints[fi].SessionID = ""
				updated++
			}
		}
	}
	return updated
}

// Enroll adds fp to personID when the person has no fingerprints for fp.ModelID
// yet, or when its maximum similarity to existing fingerprints of the same
// model is strictly below novelThresh. When capped at maxPerPerson, the most
// redundant older fingerprint of the same model is evicted.
func (l *Library) Enroll(personID string, fp Fingerprint, novelThresh float64, maxPerPerson int) (added bool, maxSim float64, err error) {
	l.rev++
	p := l.ByID(personID)
	if p == nil {
		return false, 0, ErrPersonNotFound
	}
	norm := Normalize(fp.Vector)
	if norm == nil {
		return false, 0, ErrInvalidVector
	}
	fp.Vector = norm
	if fp.CreatedAt.IsZero() {
		fp.CreatedAt = time.Now().UTC()
	}
	if fp.ID == "" {
		fp.ID = newID()
	}
	if maxPerPerson <= 0 {
		maxPerPerson = DefaultMaxFingerprintsPerPerson
	}

	var sameModel []int
	maxSim = -1
	for i, existing := range p.Fingerprints {
		if existing.ModelID != fp.ModelID {
			continue
		}
		sameModel = append(sameModel, i)
		if sim := Cosine(existing.Vector, fp.Vector); sim > maxSim {
			maxSim = sim
		}
	}
	if len(sameModel) == 0 {
		maxSim = 0
	} else if maxSim >= novelThresh {
		p.UpdatedAt = time.Now().UTC()
		return false, maxSim, nil
	}

	// Evict if adding would exceed maxPerPerson for this model: remove the
	// oldest entry among those most similar to the rest (protects acoustic diversity).
	if len(sameModel) >= maxPerPerson {
		evictIdx := pickEvictionIndex(p.Fingerprints, sameModel)
		p.Fingerprints = slices.Delete(p.Fingerprints, evictIdx, evictIdx+1)
	}
	p.Fingerprints = append(p.Fingerprints, fp)
	p.UpdatedAt = time.Now().UTC()
	return true, maxSim, nil
}

// pickEvictionIndex chooses which fingerprint index in indices to drop when
// full: prefers the fingerprint with the highest average similarity to the
// other fingerprints (most redundant), breaking ties toward the oldest.
func pickEvictionIndex(fps []Fingerprint, indices []int) int {
	if len(indices) == 0 {
		return 0
	}
	bestIdx := indices[0]
	bestScore := mathInfNeg()
	for _, idx := range indices {
		var others [][]float32
		for _, j := range indices {
			if j != idx {
				others = append(others, fps[j].Vector)
			}
		}
		redundancy := meanCosineToAll(fps[idx].Vector, others)
		// Slight preference to evict older entries among near-ties.
		if redundancy > bestScore+1e-4 || (absFloat(redundancy-bestScore) <= 1e-4 && fps[idx].CreatedAt.Before(fps[bestIdx].CreatedAt)) {
			bestScore = redundancy
			bestIdx = idx
		}
	}
	return bestIdx
}

func mathInfNeg() float64 { return -1e9 }
func absFloat(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func normalizeName(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
