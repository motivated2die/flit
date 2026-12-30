# 0017: Nemotron 3 for speakers; Parakeet stays the default speech model

- **Status:** proposed
- **Date:** 2026-12-30

## Context

transcribe.cpp 0.6.0 (2026-12-07) added both Cohere Transcribe 2 (2B and a 450M "Nano") and Nemotron 3 Diarization (8 speakers), the model [0006](0006-speakers-with-sortformer.md) was waiting for. Both run through flit's existing binding. Measurements: [research/models.md](../research/models.md#cohere-transcribe-2-measured-2026-12-30), [research/diarization.md](../research/diarization.md#nemotron-3-diarization-measured-2026-12-30).

## Options

1. **Nemotron 3 replaces Sortformer, Parakeet Ultra stays.** Large gain for speakers; needs the engine upgrade.
2. **Also make Cohere Nano the default speech model.** 1.4 points lower WER, about 1.5× as fast on CPU, half the memory. But it writes loops into silence, one of which survived the silence fix; it takes no custom vocabulary; 14 languages instead of 25.
3. **Also make Cohere 2B the default.** Lowest WER (3.0 points below Parakeet), no loops seen. But 4.2× real time on a desktop CPU at Balanced, 2.7 GB of memory, a 2.35 GB download, and no vocabulary.
4. **Stay on engine 0.4.2.** No risk, no 8 speakers.

## Decision

Option 1. The Cohere models stay in the catalog, not the default; the 2B is a candidate for an optional "most accurate" choice on PCs with a graphics card.

## Consequences

- Not shippable before the loop on engine 0.6.0's GPU path is handled: Parakeet itself looped there on one of 19 meetings, and does not on 0.4.2. Needed: `Options.SkipSilence` on by default, plus a guard that detects a repeated phrase in a chunk's result and redoes or cuts it. The guard is not written yet.
- The texts that say "up to four people" and "139 MB" change (`internal/app/window_windows.go`, `internal/app/speakers_windows.go`), and OpenMDW-1.1 goes into the licenses.
- Existing installs download the new speaker model (109 MB) and the engine's new Vulkan DLL (18 MB).

## Revisit when

- the loop guard exists and Nano passes these meetings without a loop, or
- Cohere 2 gets vocabulary support in transcribe.cpp, or
- real German meetings with references show a different order.
