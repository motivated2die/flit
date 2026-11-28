# Encryption at rest (2026-11-28)

Research into adding default at-rest encryption to **flit** on Windows (pure Go, no cgo), covering data inventory, realistic Windows threat boundaries, Windows cryptographic and unlock APIs, how comparable desktop apps solve recovery and portability, and a streaming-friendly on-disk format.

## 1. Data inventory (`%LOCALAPPDATA%\flit\`)

Every piece of user-generated content in flit currently lives in `%LOCALAPPDATA%\flit\` (or `FLIT_DATA_DIR`):

| Data | Files | Sensitivity & I/O pattern |
|---|---|---|
| **Audio tracks** | `sessions\<id>\me.m4a`, `them.m4a`, growing `.m4a.aac`, legacy `.wav` | **High** (~70 MiB/hr). Written sequentially on a writer goroutine with `Sync()` every 2 s ([`internal/capture/track.go`](../../internal/capture/track.go), [`internal/audio/m4a/m4a_windows.go`](../../internal/audio/m4a/m4a_windows.go)); read concurrently every 15 s by live transcription ([`internal/session/live.go`](../../internal/session/live.go)); remuxed on `Close()` ([`internal/audio/m4a/mp4.go`](../../internal/audio/m4a/mp4.go)); random-access sought during playback ([`internal/audio/m4a/file_windows.go`](../../internal/audio/m4a/file_windows.go), [`internal/playback/player_windows.go`](../../internal/playback/player_windows.go)); read sequentially for diarization and speaker embeddings. |
| **Transcripts & live progress** | `transcript.json`, `transcript.txt`, `transcript.md`, `live.json` | **High**. Whole-file atomic replace ([`internal/session/transcribe.go`](../../internal/session/transcribe.go)); read on demand for UI rendering, clipboard copy, and search. |
| **Notes & summaries** | `notes.md`, `notes.json`, `summary.md`, `summary.json` | **High** (private meeting notes, timestamps, custom summary instructions). Whole-file atomic replace ([`internal/session/notes.go`](../../internal/session/notes.go), [`internal/session/summary.go`](../../internal/session/summary.go)). |
| **Session metadata & speaker labels** | `meta.json`, `speakers.json` | **High** (meeting titles, calendar links/locations, participant names). Loaded across all sessions by `session.List()`. |
| **Biometric voiceprints** | `people.json`, `sessions\<id>\speaker_vectors.json` | **High** (known people's names + embedding vectors; [`internal/speakerid/store.go`](../../internal/speakerid/store.go), [`internal/session/speakerid.go`](../../internal/session/speakerid.go)). |
| **Calendar & secret settings** | `calendar.json`, `CalendarURL`, `FirstName`, `LastName`, `Vocabulary` in `config.json` | **Medium–High** (`CalendarURL` is a bearer secret; [`internal/calendar/service.go`](../../internal/calendar/service.go), [`internal/config/config.go`](../../internal/config/config.go)). Non-secret preferences (UI theme, scale, audio device IDs, language, `SetupComplete`) stay readable before vault unlock. |
| **Left unencrypted** | `models\`, `engine\`, `speaker-engine\`, `debug.log`, `running.json` | Public model/runtime binaries or operational logs already scrubbed of transcript text, titles, names, vectors, and calendar links ([`PRIVACY.md`](../../PRIVACY.md)). |

**Key architectural advantage:** Every reader and writer of audio in flit is **in-process Go** (`m4a.File`, `m4a.ParseM4A`, `m4a.WriteM4A`, `wav.File`, and `track.Open` all work over `io.ReaderAt`, and the transcription worker receives PCM over stdin pipes — never file paths). Flit therefore **never needs to decrypt audio to plaintext temp files** on disk.

## 2. Realistic Windows threat model (unpackaged Win32 `.exe`)

Traditional unpackaged Win32 processes running under the same Windows user account share access to that user's session memory and DPAPI context. Being explicit about what each layer actually stops avoids both false security and needless friction:

| Threat | Plaintext | DPAPI-only | Windows Hello (CNG/TPM) | Passphrase (Argon2id) |
|---|---|---|---|---|
| **Stolen laptop / pulled SSD / unencrypted backup / cloud sync leak / other Windows user** | Exposed | **Protected** | **Protected** | **Protected** |
| **Casual snooping at an unlocked PC** (opening `%LOCALAPPDATA%\flit` or flit UI) | Exposed | Exposed | **Protected** (while locked) | **Protected** (while locked) |
| **Opportunistic file-stealer malware** reading `%LOCALAPPDATA%` | Exposed | **Mostly protected** (offline ciphertext; targeted malware in user session can call DPAPI) | **Protected while locked** (unwrap triggers visible Hello prompt) | **Protected while locked** (key not on disk) |
| **Targeted malware running as the same Windows user *while unlocked*** | Exposed | Exposed | Exposed (same-user RAM access) | Exposed (same-user RAM access) |

Real-world Windows desktop encryption therefore targets **at-rest confidentiality**, **portable backup encryption**, and **anti-lockout recovery** first (Phase 1), with optional **interactive lock gates** (Phase 2) layered on top without changing the on-disk file format.

## 3. Windows cryptographic & unlock primitives (pure Go, no cgo)

- **Windows DPAPI (`crypt32.dll` — `CryptProtectData` / `CryptUnprotectData`, via `golang.org/x/sys/windows`):**
  - Available on every Windows 10/11 system with zero external dependencies and no TPM/Hello prerequisite.
  - Protects secrets bound to the current Windows user credentials; silent on autostart.
  - **Limitation:** Tied to the Windows user profile/SID. OS reinstalls, moving to a new PC, or certain password resets break DPAPI decryption unless an independent recovery slot exists.
- **CNG + Microsoft Passport KSP (`ncrypt.dll`, `MS_NGC_KEY_STORAGE_PROVIDER`) — planned Phase 2:**
  - Works from **unpackaged Win32 apps** (unlike WinRT `Windows.Security.Credentials.KeyCredentialManager`, which requires an MSIX/sparse package identity).
  - Creates a TPM/Hello-backed asymmetric key pair where `NCryptDecrypt` cryptographically requires a Windows Hello biometric/PIN user gesture (`NCRYPT_UI_POLICY_PROPERTY`) before unwrapping the master key.
- **WinRT `IUserConsentVerifierInterop`:**
  - Works from unpackaged Win32 with an `HWND`, **but** only returns a boolean yes/no result rather than unwrapping cryptographic material. Relying on a boolean UI check in front of a DPAPI/Credential-Manager key allows same-user processes to bypass the prompt (as documented in Bitwarden Desktop disclosures). Not recommended as a sole protector.
- **Passphrase + Argon2id (`golang.org/x/crypto/argon2`) — planned Phase 2:**
  - Fully OS-independent and portable. Never derive an offline-stored key directly from a short 4–6 digit PIN (brute-forceable offline without TPM rate-limiting).

## 4. Reference & industry patterns studied

- **AutoDoc (`references/autodoc`, AGPL-3.0, ideas only):** Uses a single 32-byte AES-256-GCM key protected by Windows DPAPI (`CryptProtectData`/`CryptUnprotectData`) and a 64 KiB chunked media format. Notable durability lessons: round-trip verify `protect → unprotect` before committing, atomic write + `fsync` + Windows rename-retry, and **fail closed** if encrypted files exist without a readable key store. Notable gaps flit avoids: AutoDoc has no recovery/export key, records plaintext `.webm`, decrypts full recordings to `%TEMP%` (2 GiB cache), lacks a final-block flag in chunk AAD, and binds JSON AAD to filenames (breaking renames). See [references/autodoc.md](../references/autodoc.md).
- **Signal Desktop:** SQLCipher AES-256 local DB wrapped with Windows DPAPI in `config.json`, paired with a high-entropy recovery key for portability/backups.
- **Cryptomator:** Envelope encryption where a random master key is wrapped by the user credential and a separate human-readable recovery key; changing credentials re-wraps the master key without touching encrypted files.
- **1Password / KeePassXC:** Envelope encryption with printable/saveable emergency/recovery kits, passphrase on cold start, and Windows Hello Quick Unlock while active in memory.

## 5. Architecture: envelope encryption & streaming formats

### Key hierarchy (`vault.json` + `vault.json.bak`)

1. At setup, flit generates a random 256-bit **Vault Master Key (VMK)** via `crypto/rand`.
2. Each encrypted file derives its own 256-bit AES-GCM key via `HKDF-SHA256(VMK, fileSalt16B, domainInfo)`.
3. `vault.json` stores `version`, `keyId` (8-byte prefix of `SHA-256("flit-vmk-id-v1" || VMK)`), `created`, and independent **Key Slots** wrapping the VMK:
   - **DPAPI slot (local Windows profile):** `CryptProtectData` with entropy `"flit-vault-dpapi-v1"` and `CRYPTPROTECT_UI_FORBIDDEN`, round-trip verified before saving. Enables zero-friction autostart and background detection.
   - **Recovery slot (always present):** Generated from 16 random bytes (128 bits) + 12-bit SHA-256 checksum, encoded in Crockford Base32 (`0–9, A–H, J–K, M–N, P–T, V–Z`; excludes `I, L, O, U`) as `FLIT-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX` (39 chars). Parser normalizes case, whitespace, hyphens, `O→0`, and `I/L→1`. Wraps VMK with `HKDF-SHA256(secret, salt, "flit-vault-recovery-v1", 32)` + AES-256-GCM.
   - **Phase 2 slots (future, same vault format):** `hello` (CNG Passport KSP) and `passphrase` (Argon2id) can be added as additional slots in `vault.json` without re-encrypting any meeting files.

### On-disk file formats (`FLIT` magic)

All encrypted files begin with the 4-byte magic `"FLIT"` and version byte `0x01`:

1. **Whole-file AEAD (`kind = 1`)** — JSON, Markdown, text files, `secrets.json`, `people.json`, `calendar.json`:
   ```text
   [4B "FLIT"][1B version=1][1B kind=1][16B salt][12B nonce][ciphertext + 16B GCM tag]
   ```
   `AAD = 34-byte header`. (Not bound to filesystem path, so renaming/moving folders or exporting works seamlessly.)

2. **Seekable Chunked AEAD (`kind = 2`)** — finalized `me.m4a`, `them.m4a`, `.wav`:
   ```text
   Header (32 B): [4B "FLIT"][1B version=1][1B kind=2][1B chunkShift=16 (64 KiB)][1B reserved=0][16B salt][8B noncePrefix]
   Chunk i:       [ciphertext (<= 65536 B)][16B GCM tag]
   ```
   - `nonce_i = noncePrefix || uint32be(i)`
   - `aad_i = header(32) || uint32be(i) || isFinalByte (0x00 or 0x01)`
   - Supports **O(1) random-access `ReadAt`** directly into `m4a.File`, `wav.File`, and `playback` with a 2-chunk (128 KiB) LRU cache — zero temp files, 0.024% size overhead, and ~20 µs per 64 KiB block on AES-NI. The `isFinalByte` prevents silent truncation at 64 KiB boundaries.

3. **Framed Append Stream AEAD (`kind = 3`)** — growing `.m4a.aac` during recording:
   ```text
   Header (32 B): [4B "FLIT"][1B version=1][1B kind=3][2B reserved=0][16B salt][8B noncePrefix]
   Record r:      [4B uint32be plainLen][ciphertext (plainLen)][16B GCM tag]
   ```
   - `nonce_r = noncePrefix || uint32be(r)`
   - `aad_r = header(32) || uint32be(r) || uint32be(plainLen)`
   - Flushed every 2 s on `Sync()`. Crash loses at most 2 s; `StreamReaderAt` ignores any incomplete trailing record and supports `Refresh()` for concurrent live transcription. On `Close()` (or `m4a.Recover`), frames remux directly into a seekable `kind = 2` encrypted `.m4a`.

## 6. Portability & phased roadmap

- **Phase 1 (current):** Default at-rest encryption for all users; reworked Welcome setup (First & Last name → mandatory Recovery Key confirmation, plus *"Import from archive…"* link); Settings → *"Export archive…"* producing a self-contained encrypted `.zip` (`archive.json`, sanitized `vault.json` with **no DPAPI blob**, non-secret `config.json`, encrypted `secrets.json`, `people.json`, `calendar.json`, and `sessions/`) + recovery key rotation.
- **Phase 2 (planned):** Optional Windows Hello (`MS_NGC_KEY_STORAGE_PROVIDER`) and/or Passphrase unlock gate on startup and Windows session lock, plus optional `crypto/hpke` public-key sealing to allow auto-recording while locked.
