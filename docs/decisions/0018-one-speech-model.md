# 0018: One speech model, Cohere Transcribe 2 Nano, and no language to choose

- **Status:** accepted
- **Date:** 2026-12-30

## Context

[0017](0017-nemotron-speakers-keep-parakeet.md) kept Parakeet Ultra because Nano wrote loops into silence, takes no vocabulary and has fewer languages. Since then the loop guard was built and Nano measured again: no loops, fewer errors than Parakeet in 19 of 19 meetings (26.4 against 28.3% of words), about 1.5× as fast on the processor, a smaller download, and names written as well as Parakeet with vocabulary. Nano follows a language hint even when it is wrong (13 → 37% errors), and needs none. Measurements: [research/models.md](../research/models.md#making-nano-the-default-what-flit-would-need-2026-12-30).

## Options

1. **Nano only, language detected.** Nothing to choose, 14 languages; Parakeet's other 15 (Czech, Swedish, Ukrainian, …) go, though flit never offered them.
2. **Nano as the default, Parakeet selectable.** A choice users can't judge, and two models to test every change against.
3. **Keep the meeting language setting for Nano.** Can only do harm: the right hint gains nothing, the wrong one ruins the transcript.

## Decision

Option 1 (the author's decision). flit has one speech model and never asks for a language, a model or a vocabulary.

## Consequences

- Meetings in Arabic, Chinese, Dutch, English, French, German, Greek, Italian, Japanese, Korean, Polish, Portuguese, Spanish and Vietnamese work without a setting, also when people switch between them. Summaries follow the transcript's main language (`summary.Language`).
- The language, model and vocabulary settings are gone from the window, the tray menu, `config.json` and `meta.json`; older files' values are ignored. Transcript headers no longer name a language.
- Names are corrected after transcription instead of boosted during it (`transcript.FixNames`): the user's own and, with voice recognition on, known people's, only when a word sounds the same.
- Chinese and Japanese take two runs per piece, since the model only times single words when told the language (`internal/engine/spaceless.go`).
- Existing installs download Nano (528 MB). The Parakeet and Sortformer files stay until the user deletes the downloaded models in Settings, which fetches the current ones again.
- A recording half transcribed while flit updates may mix two models; accepted, there are too few users for it to matter.
- The 2B model stays in the catalog for comparisons (`flit transcribe --model`).

## Revisit when

- a language outside the 14 is asked for, or
- real meetings show wrong languages being heard, or names spelled worse than before.
