# 0017: Nemotron 3 for speakers; Parakeet stays the default speech model

- **Status:** accepted; its speech model (Parakeet) superseded by [0018](0018-one-speech-model.md)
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

- Parakeet itself looped on engine 0.6.0's GPU path on one of 19 meetings, and does not on 0.4.2. So two things ship with the engine: long silences are always left out (`speechPieces`), and a guard redoes a chunk whose result repeats a phrase (`internal/pipeline/loop.go`; [research/models.md](../research/models.md#loops-in-silence)).
- Existing installs download the new speaker model (109 MB) and, with the graphics processor on, the engine's new Vulkan DLL (18 MB). The old speaker model (139 MB) stays in the models folder, unused; nothing removes it yet.
- Sortformer stays in the catalog for comparisons (`flit transcribe --diar-model`).

## Revisit when

- Nano passes all these meetings without a loop now that the guard exists (checked on one so far), or
- Cohere 2 gets vocabulary support in transcribe.cpp, or
- real German meetings with references show a different order.
