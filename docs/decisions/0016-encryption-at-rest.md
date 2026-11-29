# 0016. Default at-rest encryption with envelope keys and portable archives

- **Status:** accepted
- **Date:** 2026-11-28

## Context

flit stores sensitive meeting audio (`me.m4a`, `them.m4a`), transcripts, user notes, local summaries, speaker labels, biometric voiceprints (`people.json`, `speaker_vectors.json`), and secret calendar subscription links in `%LOCALAPPDATA%\flit\`. Leaving these files in plaintext exposes sensitive conversations to device theft, pulled drives, unencrypted backups, cloud-synced folders, and other Windows users.

We also want:
1. One predictable default user flow and storage format rather than maintaining separate encrypted/unencrypted modes.
2. Zero-risk of permanent user lockout (Windows DPAPI keys break across OS reinstalls, PC migrations, or account resets).
3. Easy data portability via encrypted archive export/import.
4. No plaintext temp files during recording, live transcription, remuxing, or playback, and zero cgo or heavy external dependencies.

See [research/encryption-at-rest.md](../research/encryption-at-rest.md) for the full threat model, Windows API evaluation, and format specification.

## Options

### A. Opt-in encryption with DPAPI-only key (AutoDoc style)
- Pros: zero onboarding change.
- Cons: leaves most users unencrypted by default, requires maintaining dual code paths, permanently locks users out on Windows reinstall/PC migration, and decrypting audio to `%TEMP%` leaks plaintext.

### B. Windows Hello / Passphrase lock mandatory on day one
- Pros: protects against casual snooping on an unlocked desktop.
- Cons: breaks flit's silent autostart and auto-record-on-meeting UX unless paired with an asymmetric locked-recording flow (`crypto/hpke`) and unlock UI, delaying the core at-rest protection.

### C. Envelope encryption by default (DPAPI + Recovery Key), in-process streaming AEAD, and portable encrypted `.zip` archives (Phase 1)
- Pros: encrypts all user data by default from first setup; stores a random 256-bit Vault Master Key wrapped independently by Windows DPAPI (seamless local autostart) and a `FLIT-` Crockford Base32 recovery code with checksum (portability & OS-reset recovery); streams and seeks audio purely in-process via `io.ReaderAt` with zero plaintext temp files; cleanly supports adding Windows Hello (`ncrypt.dll`) and passphrase slots later without re-encrypting recordings.
- Cons: requires a 2-step first-run Welcome screen (and one-time recovery key prompt when upgrading existing unencrypted installs).

## Decision

Adopt **Option C**. Enable AES-256-GCM + HKDF-SHA256 envelope encryption (`internal/vault`) by default for all users:
- **Key management (`vault.json` + `vault.json.bak`):** Wrap a random 256-bit Vault Master Key in two slots — Windows DPAPI (`CryptProtectData` with `CRYPTPROTECT_UI_FORBIDDEN`) and a 128-bit Crockford Base32 recovery key (`FLIT-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX`, 12-bit checksum). Fail closed (`ErrVaultMissingWithData`) if encrypted data exists without a valid vault.
- **No plaintext temp files:** Encrypt whole small files (`KindWhole`), seekable 64 KiB chunked audio (`KindChunked` for `.m4a`/`.wav`), and crash-safe append-streamed recordings (`KindStream` for growing `.aac`) directly inside Go's I/O interfaces.
- **Reworked Welcome & Portability:** Prompt new users for their name on Step 1 (with an *"Import from archive…"* link) and to save their `FLIT-` recovery key on Step 2 before completing setup; prompt existing unencrypted installs once to save their recovery key and migrate in the background. Support full encrypted `.zip` export from Settings and recovery-key-authenticated import on Welcome/Unlock.

## Consequences

- Every meeting recording, transcript, note, summary, voiceprint, calendar cache, and `secrets.json` (`CalendarURL`, name, vocabulary) is encrypted at rest with no plaintext user data on disk.
- Exported `.zip` archives omit the local DPAPI blob so they only unlock with the user's `FLIT-` recovery key on another PC.
- Explorer's *"Open recordings folder"* shows encrypted files; users share or back up readable files via copy/export actions inside flit.
- Future Phase 2 work can add Windows Hello (`MS_NGC_KEY_STORAGE_PROVIDER`) and passphrase key slots directly to `vault.json` without changing the file format or re-encrypting sessions.

## Revisit when

- Implementing Phase 2 interactive unlock (Windows Hello via `ncrypt.dll` Passport KSP, passphrase via Argon2id, and optional `crypto/hpke` sealed recording while locked).
