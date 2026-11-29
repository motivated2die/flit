package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

const (
	// crockfordAlphabet is Crockford's Base32 alphabet (excludes I, L, O, U).
	crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	recoveryPrefix    = "FLIT"
	recoveryRawChars  = 28 // 128-bit secret + 12-bit checksum = 140 bits = 28 * 5 bits
	recoveryChkInfo   = "flit-recovery-chk-v1"
)

var (
	// ErrInvalidRecoveryFormat reports that a recovery code is malformed.
	ErrInvalidRecoveryFormat = errors.New("vault: invalid recovery key format")
	// ErrRecoveryChecksum reports that a recovery code failed its checksum (likely a typo).
	ErrRecoveryChecksum = errors.New("vault: recovery key checksum mismatch")
)

var crockfordDecode [256]int8

func init() {
	for i := range crockfordDecode {
		crockfordDecode[i] = -1
	}
	for i := 0; i < len(crockfordAlphabet); i++ {
		crockfordDecode[crockfordAlphabet[i]] = int8(i)
	}
	// Crockford error-tolerance aliases.
	crockfordDecode['O'] = 0
	crockfordDecode['I'] = 1
	crockfordDecode['L'] = 1
}

// GenerateRecoveryCode creates a random 128-bit recovery secret and formats it
// with a 12-bit SHA-256 checksum as FLIT-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX.
func GenerateRecoveryCode() (code string, secret [16]byte, err error) {
	if _, err = rand.Read(secret[:]); err != nil {
		return "", secret, err
	}
	return FormatRecoveryCode(secret), secret, nil
}

// FormatRecoveryCode formats a 16-byte recovery secret with its 12-bit checksum.
func FormatRecoveryCode(secret [16]byte) string {
	chk := recoveryChecksum(secret)
	// Pack 16 bytes (128 bits) + 12-bit checksum = 140 bits into 28 Base32 chars.
	var bits uint64
	var nbits int
	var chars [recoveryRawChars]byte
	outIdx := 0

	pushByte := func(b byte) {
		bits = (bits << 8) | uint64(b)
		nbits += 8
		for nbits >= 5 {
			nbits -= 5
			chars[outIdx] = crockfordAlphabet[(bits>>nbits)&0x1F]
			outIdx++
		}
	}
	for _, b := range secret {
		pushByte(b)
	}
	// Push remaining 12 checksum bits (8 + 4).
	pushByte(byte(chk >> 4))
	bits = (bits << 4) | uint64(chk&0x0F)
	nbits += 4
	for nbits >= 5 {
		nbits -= 5
		chars[outIdx] = crockfordAlphabet[(bits>>nbits)&0x1F]
		outIdx++
	}

	var sb strings.Builder
	sb.Grow(len(recoveryPrefix) + recoveryRawChars + 7)
	sb.WriteString(recoveryPrefix)
	for i := 0; i < recoveryRawChars; i += 4 {
		sb.WriteByte('-')
		sb.Write(chars[i : i+4])
	}
	return sb.String()
}

// ParseRecoveryCode normalizes and validates a user-entered recovery code,
// returning the 16-byte recovery secret if both format and checksum match.
func ParseRecoveryCode(input string) ([16]byte, error) {
	var secret [16]byte
	clean := normalizeRecoveryInput(input)
	if len(clean) != recoveryRawChars {
		return secret, ErrInvalidRecoveryFormat
	}

	var raw [18]byte // 140 bits = 17.5 bytes (top 4 bits of raw[17] unused)
	var bits uint64
	var nbits int
	byteIdx := 0

	for i := 0; i < len(clean); i++ {
		c := clean[i]
		v := crockfordDecode[c]
		if v < 0 {
			return secret, ErrInvalidRecoveryFormat
		}
		bits = (bits << 5) | uint64(v)
		nbits += 5
		if nbits >= 8 {
			nbits -= 8
			raw[byteIdx] = byte((bits >> nbits) & 0xFF)
			byteIdx++
		}
	}
	// 28 * 5 = 140 bits = 17*8 + 4 remaining bits.
	raw[17] = byte((bits & 0x0F) << 4)

	copy(secret[:], raw[:16])
	gotChk := (uint16(raw[16]) << 4) | (uint16(raw[17]) >> 4)
	wantChk := recoveryChecksum(secret)

	gotB := [2]byte{byte(gotChk >> 8), byte(gotChk)}
	wantB := [2]byte{byte(wantChk >> 8), byte(wantChk)}
	if subtle.ConstantTimeCompare(gotB[:], wantB[:]) != 1 {
		clear(secret[:])
		return secret, ErrRecoveryChecksum
	}
	return secret, nil
}

// FormatRecoveryFile formats a human-readable text kit for "Save to file...".
func FormatRecoveryFile(code string, created time.Time) string {
	return fmt.Sprintf(
		"flit Recovery Key\r\n"+
			"Created: %s\r\n\r\n"+
			"%s\r\n\r\n"+
			"Keep this key in a safe place (such as a password manager).\r\n"+
			"You need it to import an encrypted backup on another PC or recover your meetings after a Windows reset.\r\n",
		created.Local().Format("2006-01-02 15:04"),
		code,
	)
}

func normalizeRecoveryInput(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		if r > 0x7F {
			return ""
		}
		b.WriteByte(byte(r))
	}
	out := b.String()
	if strings.HasPrefix(out, recoveryPrefix) && len(out) == len(recoveryPrefix)+recoveryRawChars {
		out = out[len(recoveryPrefix):]
	}
	return out
}

func recoveryChecksum(secret [16]byte) uint16 {
	h := sha256.New()
	h.Write([]byte(recoveryChkInfo))
	h.Write(secret[:])
	sum := h.Sum(nil)
	return (uint16(sum[0]) << 4) | (uint16(sum[1]) >> 4)
}
