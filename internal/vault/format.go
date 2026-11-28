package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

const (
	// Magic identifies all FLIT-encrypted files on disk.
	Magic = "FLIT"

	fileFormatVersion = 1

	// KindWhole is a whole-file AEAD envelope (JSON, Markdown, text).
	KindWhole = 1
	// KindChunked is an O(1) random-access seekable 64 KiB chunked AEAD file (.m4a, .wav).
	KindChunked = 2
	// KindStream is a crash-safe framed append AEAD stream (growing .aac, .wav).
	KindStream = 3

	defaultChunkShift = 16
	defaultChunkSize  = 1 << defaultChunkShift // 64 KiB
	gcmTagSize        = 16

	wholeHeaderSize   = 34 // 4 magic + 1 ver + 1 kind + 16 salt + 12 nonce
	chunkedHeaderSize = 32 // 4 magic + 1 ver + 1 kind + 1 shift + 1 reserved + 16 salt + 8 noncePrefix
	streamHeaderSize  = 32 // 4 magic + 1 ver + 1 kind + 2 reserved + 16 salt + 8 noncePrefix

	maxStreamRecordPlain = 4 << 20 // 4 MiB sanity cap per append record
	chunkCacheCap        = 2

	infoWhole   = "flit-file-whole-v1"
	infoChunked = "flit-file-chunked-v1"
	infoStream  = "flit-file-stream-v1"
)

// AudioReader is an io.ReaderAt + Size + Refresh handle implemented by both
// plaintext files and encrypted chunked/stream audio files.
type AudioReader interface {
	io.ReaderAt
	io.Closer
	Size() int64
	Refresh() error
}

// SyncWriteCloser is a streaming file writer that supports Sync() and Close().
type SyncWriteCloser interface {
	io.WriteCloser
	Sync() error
}

// IsEncryptedHeader reports whether head begins with the FLIT v1 header magic.
func IsEncryptedHeader(head []byte) bool {
	return len(head) >= 6 &&
		head[0] == Magic[0] && head[1] == Magic[1] && head[2] == Magic[2] && head[3] == Magic[3] &&
		head[4] == fileFormatVersion &&
		(head[5] == KindWhole || head[5] == KindChunked || head[5] == KindStream)
}

// IsEncryptedFile inspects the first 6 bytes of path and reports whether it is
// a FLIT-encrypted file.
func IsEncryptedFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [6]byte
	n, _ := f.ReadAt(head[:], 0)
	return IsEncryptedHeader(head[:n])
}

// EncryptBytes encrypts plain into a KindWhole envelope.
func (v *Vault) EncryptBytes(plain []byte) ([]byte, error) {
	var hdr [wholeHeaderSize]byte
	copy(hdr[0:4], Magic)
	hdr[4] = fileFormatVersion
	hdr[5] = KindWhole
	if _, err := rand.Read(hdr[6:22]); err != nil {
		return nil, err
	}
	if _, err := rand.Read(hdr[22:34]); err != nil {
		return nil, err
	}
	key, err := v.deriveFileKey(hdr[6:22], infoWhole)
	if err != nil {
		return nil, err
	}
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := make([]byte, wholeHeaderSize, wholeHeaderSize+len(plain)+gcmTagSize)
	copy(out, hdr[:])
	out = gcm.Seal(out, hdr[22:34], plain, hdr[:])
	return out, nil
}

// DecryptBytes decrypts a KindWhole envelope.
func (v *Vault) DecryptBytes(enc []byte) ([]byte, error) {
	if len(enc) < wholeHeaderSize+gcmTagSize {
		return nil, ErrCorruptFile
	}
	if string(enc[0:4]) != Magic || enc[4] != fileFormatVersion || enc[5] != KindWhole {
		return nil, ErrCorruptFile
	}
	key, err := v.deriveFileKey(enc[6:22], infoWhole)
	if err != nil {
		return nil, err
	}
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, enc[22:34], enc[wholeHeaderSize:], enc[:wholeHeaderSize])
	if err != nil {
		return nil, ErrCorruptFile
	}
	return plain, nil
}

// ReadFile reads path and decrypts it if it has a FLIT KindWhole header, or
// returns raw bytes if unencrypted (legacy migration compatibility).
func (v *Vault) ReadFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) >= 6 && string(b[0:4]) == Magic && b[4] == fileFormatVersion {
		if b[5] != KindWhole {
			return nil, fmt.Errorf("vault: %s uses audio stream format %d", path, b[5])
		}
		return v.DecryptBytes(b)
	}
	return b, nil
}

// WriteFileAtomic encrypts plain as KindWhole and replaces path atomically.
func (v *Vault) WriteFileAtomic(path string, plain []byte) error {
	enc, err := v.EncryptBytes(plain)
	if err != nil {
		return err
	}
	return writeFileAtomicRaw(path, enc)
}

// --- Seekable Chunked AEAD (KindChunked) ------------------------------------

// ChunkedWriter writes a finalized KindChunked encrypted file.
type ChunkedWriter struct {
	f           *os.File
	gcm         cipher.AEAD
	hdr         [chunkedHeaderSize]byte
	noncePrefix [8]byte
	chunkSize   int
	buf         []byte
	chunkIdx    uint32
	closed      bool
	err         error
}

// NewChunkedWriter wraps dst (created file at offset 0) with a KindChunked AEAD writer.
func (v *Vault) NewChunkedWriter(dst *os.File) (*ChunkedWriter, error) {
	var hdr [chunkedHeaderSize]byte
	copy(hdr[0:4], Magic)
	hdr[4] = fileFormatVersion
	hdr[5] = KindChunked
	hdr[6] = defaultChunkShift
	hdr[7] = 0
	if _, err := rand.Read(hdr[8:24]); err != nil {
		return nil, err
	}
	if _, err := rand.Read(hdr[24:32]); err != nil {
		return nil, err
	}
	gcm, err := v.newAEAD(hdr[8:24], infoChunked)
	if err != nil {
		return nil, err
	}
	if _, err := dst.Write(hdr[:]); err != nil {
		return nil, err
	}
	w := &ChunkedWriter{
		f:         dst,
		gcm:       gcm,
		hdr:       hdr,
		chunkSize: defaultChunkSize,
		buf:       make([]byte, 0, defaultChunkSize+4096),
	}
	copy(w.noncePrefix[:], hdr[24:32])
	return w, nil
}

// Write appends plaintext bytes, encrypting full 64 KiB non-final chunks as data arrives.
func (w *ChunkedWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errors.New("vault: chunked writer closed")
	}
	if w.err != nil {
		return 0, w.err
	}
	w.buf = append(w.buf, p...)
	// Keep at least 1 byte buffered until Close so isFinal=0 is only used when
	// more bytes are guaranteed to follow.
	for len(w.buf) > w.chunkSize {
		if err := w.writeChunk(w.buf[:w.chunkSize], false); err != nil {
			w.err = err
			return 0, err
		}
		copy(w.buf, w.buf[w.chunkSize:])
		w.buf = w.buf[:len(w.buf)-w.chunkSize]
	}
	return len(p), nil
}

// Sync flushes OS file buffers.
func (w *ChunkedWriter) Sync() error {
	if w.closed {
		return nil
	}
	return w.f.Sync()
}

// Close seals any remaining buffered plaintext as the final chunk, syncs, and closes f.
func (w *ChunkedWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if w.err == nil && len(w.buf) > 0 {
		w.err = w.writeChunk(w.buf, true)
		clear(w.buf)
		w.buf = nil
	}
	if w.err == nil {
		w.err = w.f.Sync()
	}
	cerr := w.f.Close()
	if w.err != nil {
		return w.err
	}
	return cerr
}

func (w *ChunkedWriter) writeChunk(plain []byte, final bool) error {
	var nonce [12]byte
	copy(nonce[:8], w.noncePrefix[:])
	binary.BigEndian.PutUint32(nonce[8:12], w.chunkIdx)

	var aad [chunkedHeaderSize + 5]byte
	copy(aad[:chunkedHeaderSize], w.hdr[:])
	binary.BigEndian.PutUint32(aad[chunkedHeaderSize:chunkedHeaderSize+4], w.chunkIdx)
	if final {
		aad[chunkedHeaderSize+4] = 1
	}

	sealed := w.gcm.Seal(nil, nonce[:], plain, aad[:])
	w.chunkIdx++
	_, err := w.f.Write(sealed)
	return err
}

type cachedChunk struct {
	idx   uint32
	plain []byte
}

// ChunkedReaderAt provides O(1) random-access reads over a KindChunked file.
type ChunkedReaderAt struct {
	mu          sync.Mutex
	f           *os.File
	gcm         cipher.AEAD
	hdr         [chunkedHeaderSize]byte
	noncePrefix [8]byte
	chunkSize   int64
	plainSize   int64
	numChunks   uint32
	cache       [chunkCacheCap]cachedChunk
	cacheValid  [chunkCacheCap]bool
	nextSlot    int
}

func openChunkedReader(v *Vault, f *os.File, hdr []byte) (*ChunkedReaderAt, error) {
	if len(hdr) < chunkedHeaderSize {
		return nil, ErrCorruptFile
	}
	shift := hdr[6]
	if shift < 10 || shift > 20 {
		return nil, ErrCorruptFile
	}
	chunkSize := int64(1) << shift
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	encBody := st.Size() - chunkedHeaderSize
	if encBody < 0 {
		return nil, ErrCorruptFile
	}
	var plainSize int64
	var numChunks uint32
	if encBody > 0 {
		encChunk := chunkSize + gcmTagSize
		full := encBody / encChunk
		rem := encBody % encChunk
		switch {
		case rem == 0:
			numChunks = uint32(full)
			plainSize = full * chunkSize
		case rem <= gcmTagSize:
			return nil, ErrCorruptFile
		default:
			numChunks = uint32(full + 1)
			plainSize = full*chunkSize + (rem - gcmTagSize)
		}
	}
	gcm, err := v.newAEAD(hdr[8:24], infoChunked)
	if err != nil {
		return nil, err
	}
	r := &ChunkedReaderAt{
		f:         f,
		gcm:       gcm,
		chunkSize: chunkSize,
		plainSize: plainSize,
		numChunks: numChunks,
	}
	copy(r.hdr[:], hdr[:chunkedHeaderSize])
	copy(r.noncePrefix[:], hdr[24:32])
	return r, nil
}

// Size returns the decrypted plaintext byte length.
func (r *ChunkedReaderAt) Size() int64 { return r.plainSize }

// Refresh is a no-op for finalized chunked files.
func (r *ChunkedReaderAt) Refresh() error { return nil }

// Close closes the underlying file.
func (r *ChunkedReaderAt) Close() error { return r.f.Close() }

// ReadAt reads decrypted bytes starting at plaintext offset off.
func (r *ChunkedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("vault: negative ReadAt offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= r.plainSize {
		return 0, io.EOF
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	total := 0
	for total < len(p) && off < r.plainSize {
		idx := uint32(off / r.chunkSize)
		inChunk := int(off % r.chunkSize)
		plain, err := r.getChunkLocked(idx)
		if err != nil {
			return total, err
		}
		if inChunk >= len(plain) {
			break
		}
		n := copy(p[total:], plain[inChunk:])
		total += n
		off += int64(n)
	}
	if total < len(p) {
		return total, io.EOF
	}
	return total, nil
}

func (r *ChunkedReaderAt) getChunkLocked(idx uint32) ([]byte, error) {
	for i := range r.cacheValid {
		if r.cacheValid[i] && r.cache[i].idx == idx {
			return r.cache[i].plain, nil
		}
	}
	encChunk := r.chunkSize + gcmTagSize
	encOff := int64(chunkedHeaderSize) + int64(idx)*encChunk
	wantPlain := r.chunkSize
	if idx == r.numChunks-1 {
		rem := r.plainSize - int64(idx)*r.chunkSize
		if rem > 0 {
			wantPlain = rem
		}
	}
	encBuf := make([]byte, wantPlain+gcmTagSize)
	if _, err := io.ReadFull(io.NewSectionReader(r.f, encOff, int64(len(encBuf))), encBuf); err != nil {
		return nil, err
	}

	var nonce [12]byte
	copy(nonce[:8], r.noncePrefix[:])
	binary.BigEndian.PutUint32(nonce[8:12], idx)

	var aad [chunkedHeaderSize + 5]byte
	copy(aad[:chunkedHeaderSize], r.hdr[:])
	binary.BigEndian.PutUint32(aad[chunkedHeaderSize:chunkedHeaderSize+4], idx)
	if idx == r.numChunks-1 {
		aad[chunkedHeaderSize+4] = 1
	}

	plain, err := r.gcm.Open(nil, nonce[:], encBuf, aad[:])
	if err != nil {
		return nil, ErrCorruptFile
	}
	slot := r.nextSlot
	r.nextSlot = (r.nextSlot + 1) % chunkCacheCap
	r.cache[slot] = cachedChunk{idx: idx, plain: plain}
	r.cacheValid[slot] = true
	return plain, nil
}

// --- Framed Append Stream AEAD (KindStream) ---------------------------------

// StreamWriter writes crash-safe authenticated append records on Sync/Close.
type StreamWriter struct {
	f           *os.File
	gcm         cipher.AEAD
	hdr         [streamHeaderSize]byte
	noncePrefix [8]byte
	buf         []byte
	recIdx      uint32
	closed      bool
	err         error
}

// NewStreamWriter wraps dst (created file at offset 0) with a KindStream AEAD writer.
func (v *Vault) NewStreamWriter(dst *os.File) (*StreamWriter, error) {
	var hdr [streamHeaderSize]byte
	copy(hdr[0:4], Magic)
	hdr[4] = fileFormatVersion
	hdr[5] = KindStream
	if _, err := rand.Read(hdr[8:24]); err != nil {
		return nil, err
	}
	if _, err := rand.Read(hdr[24:32]); err != nil {
		return nil, err
	}
	gcm, err := v.newAEAD(hdr[8:24], infoStream)
	if err != nil {
		return nil, err
	}
	if _, err := dst.Write(hdr[:]); err != nil {
		return nil, err
	}
	if err := dst.Sync(); err != nil {
		return nil, err
	}
	w := &StreamWriter{
		f:   dst,
		gcm: gcm,
		hdr: hdr,
		buf: make([]byte, 0, defaultChunkSize+4096),
	}
	copy(w.noncePrefix[:], hdr[24:32])
	return w, nil
}

// Write buffers plaintext and flushes 64 KiB authenticated records when full.
func (w *StreamWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errors.New("vault: stream writer closed")
	}
	if w.err != nil {
		return 0, w.err
	}
	w.buf = append(w.buf, p...)
	for len(w.buf) >= defaultChunkSize {
		if err := w.flushRecord(w.buf[:defaultChunkSize]); err != nil {
			w.err = err
			return 0, err
		}
		copy(w.buf, w.buf[defaultChunkSize:])
		w.buf = w.buf[:len(w.buf)-defaultChunkSize]
	}
	return len(p), nil
}

// Sync seals any buffered plaintext into an authenticated record and syncs f.
func (w *StreamWriter) Sync() error {
	if w.closed {
		return nil
	}
	if w.err != nil {
		return w.err
	}
	if len(w.buf) > 0 {
		if err := w.flushRecord(w.buf); err != nil {
			w.err = err
			return err
		}
		w.buf = w.buf[:0]
	}
	return w.f.Sync()
}

// Close flushes remaining buffered bytes, syncs, and closes the underlying file.
func (w *StreamWriter) Close() error {
	if w.closed {
		return nil
	}
	err := w.Sync()
	w.closed = true
	clear(w.buf)
	w.buf = nil
	cerr := w.f.Close()
	if err != nil {
		return err
	}
	return cerr
}

func (w *StreamWriter) flushRecord(plain []byte) error {
	if len(plain) == 0 {
		return nil
	}
	plainLen := uint32(len(plain))
	var nonce [12]byte
	copy(nonce[:8], w.noncePrefix[:])
	binary.BigEndian.PutUint32(nonce[8:12], w.recIdx)

	var aad [streamHeaderSize + 8]byte
	copy(aad[:streamHeaderSize], w.hdr[:])
	binary.BigEndian.PutUint32(aad[streamHeaderSize:streamHeaderSize+4], w.recIdx)
	binary.BigEndian.PutUint32(aad[streamHeaderSize+4:streamHeaderSize+8], plainLen)

	sealed := w.gcm.Seal(nil, nonce[:], plain, aad[:])
	var recHdr [4]byte
	binary.BigEndian.PutUint32(recHdr[:], plainLen)
	w.recIdx++
	if _, err := w.f.Write(recHdr[:]); err != nil {
		return err
	}
	_, err := w.f.Write(sealed)
	return err
}

type streamRec struct {
	plainOff int64
	encOff   int64
	plainLen int
}

// StreamReaderAt reads an append-only KindStream file, supporting concurrent growth via Refresh.
type StreamReaderAt struct {
	mu          sync.Mutex
	f           *os.File
	gcm         cipher.AEAD
	hdr         [streamHeaderSize]byte
	noncePrefix [8]byte
	scannedOff  int64
	plainSize   int64
	records     []streamRec
	cachedIdx   int
	cachedPlain []byte
}

func openStreamReader(v *Vault, f *os.File, hdr []byte) (*StreamReaderAt, error) {
	if len(hdr) < streamHeaderSize {
		return nil, ErrCorruptFile
	}
	gcm, err := v.newAEAD(hdr[8:24], infoStream)
	if err != nil {
		return nil, err
	}
	r := &StreamReaderAt{
		f:          f,
		gcm:        gcm,
		scannedOff: streamHeaderSize,
		cachedIdx:  -1,
	}
	copy(r.hdr[:], hdr[:streamHeaderSize])
	copy(r.noncePrefix[:], hdr[24:32])
	if err := r.Refresh(); err != nil {
		return nil, err
	}
	return r, nil
}

// Size returns the plaintext byte length across all complete records scanned so far.
func (r *StreamReaderAt) Size() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.plainSize
}

// Refresh scans newly appended complete records (ignoring any incomplete trailing record).
func (r *StreamReaderAt) Refresh() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, err := r.f.Stat()
	if err != nil {
		return err
	}
	fileSize := st.Size()
	var lenBuf [4]byte
	for r.scannedOff+4 <= fileSize {
		n, err := r.f.ReadAt(lenBuf[:], r.scannedOff)
		if n < 4 || (err != nil && err != io.EOF) {
			break
		}
		plainLen := int(binary.BigEndian.Uint32(lenBuf[:]))
		if plainLen <= 0 || plainLen > maxStreamRecordPlain {
			break
		}
		recSize := int64(4) + int64(plainLen) + gcmTagSize
		if r.scannedOff+recSize > fileSize {
			break // trailing incomplete record after crash or concurrent write
		}
		r.records = append(r.records, streamRec{
			plainOff: r.plainSize,
			encOff:   r.scannedOff,
			plainLen: plainLen,
		})
		r.plainSize += int64(plainLen)
		r.scannedOff += recSize
	}
	return nil
}

// Close closes the underlying file.
func (r *StreamReaderAt) Close() error { return r.f.Close() }

// ReadAt reads decrypted bytes starting at plaintext offset off.
func (r *StreamReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("vault: negative ReadAt offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if off >= r.plainSize {
		return 0, io.EOF
	}
	total := 0
	for total < len(p) && off < r.plainSize {
		idx := sort.Search(len(r.records), func(i int) bool {
			return r.records[i].plainOff+int64(r.records[i].plainLen) > off
		})
		if idx >= len(r.records) {
			break
		}
		rec := r.records[idx]
		plain, err := r.getRecordLocked(idx, rec)
		if err != nil {
			return total, err
		}
		inRec := int(off - rec.plainOff)
		if inRec < 0 || inRec >= len(plain) {
			break
		}
		n := copy(p[total:], plain[inRec:])
		total += n
		off += int64(n)
	}
	if total < len(p) {
		return total, io.EOF
	}
	return total, nil
}

func (r *StreamReaderAt) getRecordLocked(idx int, rec streamRec) ([]byte, error) {
	if r.cachedIdx == idx && r.cachedPlain != nil {
		return r.cachedPlain, nil
	}
	encBuf := make([]byte, rec.plainLen+gcmTagSize)
	if _, err := io.ReadFull(io.NewSectionReader(r.f, rec.encOff+4, int64(len(encBuf))), encBuf); err != nil {
		return nil, err
	}
	var nonce [12]byte
	copy(nonce[:8], r.noncePrefix[:])
	binary.BigEndian.PutUint32(nonce[8:12], uint32(idx))

	var aad [streamHeaderSize + 8]byte
	copy(aad[:streamHeaderSize], r.hdr[:])
	binary.BigEndian.PutUint32(aad[streamHeaderSize:streamHeaderSize+4], uint32(idx))
	binary.BigEndian.PutUint32(aad[streamHeaderSize+4:streamHeaderSize+8], uint32(rec.plainLen))

	plain, err := r.gcm.Open(nil, nonce[:], encBuf, aad[:])
	if err != nil {
		return nil, ErrCorruptFile
	}
	r.cachedIdx = idx
	r.cachedPlain = plain
	return plain, nil
}

func (v *Vault) newAEAD(salt []byte, info string) (cipher.AEAD, error) {
	key, err := v.deriveFileKey(salt, info)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func inspectHeader(f *os.File) ([]byte, bool, error) {
	var hdr [64]byte
	n, err := f.ReadAt(hdr[:], 0)
	if err != nil && err != io.EOF {
		return nil, false, err
	}
	head := hdr[:n]
	return head, IsEncryptedHeader(head), nil
}

// plainAudioReader adapts an unencrypted *os.File to AudioReader.
type plainAudioReader struct {
	f *os.File
}

func (p plainAudioReader) ReadAt(dst []byte, off int64) (int, error) { return p.f.ReadAt(dst, off) }
func (p plainAudioReader) Close() error                              { return p.f.Close() }
func (p plainAudioReader) Refresh() error                            { return nil }
func (p plainAudioReader) Size() int64 {
	st, err := p.f.Stat()
	if err != nil {
		return 0
	}
	return st.Size()
}

// openAudioWithVault opens path using v when encrypted (failing closed if v == nil).
func openAudioWithVault(path string, v *Vault) (AudioReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	hdr, encrypted, err := inspectHeader(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	if !encrypted {
		return plainAudioReader{f: f}, nil
	}
	if v == nil {
		f.Close()
		return nil, ErrVaultLocked
	}
	switch hdr[5] {
	case KindChunked:
		r, err := openChunkedReader(v, f, hdr)
		if err != nil {
			f.Close()
			return nil, err
		}
		return r, nil
	case KindStream:
		r, err := openStreamReader(v, f, hdr)
		if err != nil {
			f.Close()
			return nil, err
		}
		return r, nil
	default:
		f.Close()
		return nil, fmt.Errorf("vault: %s is not an audio format (%d)", path, hdr[5])
	}
}

// streamEncryptChunkedFromFile copies plaintext from srcPath into a new KindChunked file at dstPath,
// closing srcPath before atomically replacing dstPath (required on Windows when srcPath == dstPath).
func (v *Vault) streamEncryptChunkedFromFile(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".*.enc.tmp")
	if err != nil {
		src.Close()
		return err
	}
	tmp := f.Name()
	cw, err := v.NewChunkedWriter(f)
	if err != nil {
		src.Close()
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_, copyErr := io.Copy(cw, src)
	_ = src.Close()
	if copyErr != nil {
		_ = cw.Close()
		_ = os.Remove(tmp)
		return copyErr
	}
	if err := cw.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := WriteAtomicRenameRetry(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// streamEncryptAppendFromFile copies plaintext from srcPath into a new KindStream file at dstPath,
// closing srcPath before atomically replacing dstPath.
func (v *Vault) streamEncryptAppendFromFile(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".*.enc.tmp")
	if err != nil {
		src.Close()
		return err
	}
	tmp := f.Name()
	sw, err := v.NewStreamWriter(f)
	if err != nil {
		src.Close()
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_, copyErr := io.Copy(sw, src)
	_ = src.Close()
	if copyErr != nil {
		_ = sw.Close()
		_ = os.Remove(tmp)
		return copyErr
	}
	if err := sw.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := WriteAtomicRenameRetry(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// CopyEncryptedToStream reads plaintext from an AudioReader (encrypted or plain)
// into a writer, useful for tests and tools.
func CopyAllReaderAt(r AudioReader) ([]byte, error) {
	sz := r.Size()
	if sz <= 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	buf.Grow(int(sz))
	_, err := io.Copy(&buf, io.NewSectionReader(r, 0, sz))
	return buf.Bytes(), err
}
