# Speech models for German and English

## Source of the numbers

All figures below come from Handy's bundled catalog (`src-tauri/src/catalog/catalog.json` at Handy `4807c21`, built from transcribe.cpp 0.4.0). WER is the catalog's word error rate per language on its own test sets; **cpu×** and **gpu×** are real-time factors on the catalog's benchmark machine (how many seconds of audio per second of compute). They are good for **ranking**, not for predicting our numbers: the test sets are read or clean speech, not German meetings over Teams. Our own measurements go into [long-form-chunking.md](long-form-chunking.md#experiment-plan).

Size is the default quantization's file (Q8_0 unless noted).

## Candidates that cover German and English

| Model | Params | Size | WER en | WER de | cpu× | gpu× | Timestamps | Lang. detect | Vocabulary | License |
|---|---:|---:|---:|---:|---:|---:|:-:|:-:|:-:|---|
| **parakeet-ultra** | 627M | 740 MB | 4.26 | 4.58 | 13.3 | 23.0 | yes | yes | yes | CC-BY-4.0 |
| parakeet-tdt-0.6b-v3 | 627M | 740 MB | 4.83 | 5.24 | 13.7 | 25.1 | yes | yes | yes | CC-BY-4.0 |
| parakeet-primeline | 627M | 740 MB | 4.82 | 5.98 | 13.6 | 25.0 | yes | yes | yes | CC-BY-4.0 |
| orukeet | 627M | 740 MB | 4.43 | 5.64 | 13.6 | 25.1 | yes | yes | yes | CC-BY-SA-4.0 |
| canary-1b-v2 | 980M | 1.1 GB | 4.47 | 4.46 | 8.3 | 14.1 | no¹ | no | no | CC-BY-4.0 |
| canary-180m-flash | 189M | 218 MB | 5.98 | 7.33 | 21.7 | 33.1 | no¹ | no | no | CC-BY-4.0 |
| whisper-large-v3-turbo | 809M | 886 MB | 4.38 | 4.54 | 1.4 | 3.1 | yes | yes | yes + prompt | Apache-2.0 |
| whisper-large-v3 | 1.5B | 1.7 GB | 4.03 | 4.13 | 1.0 | 2.0 | yes | yes | yes + prompt | Apache-2.0 |
| cohere-transcribe-03-2026 | 2.0B | 2.4 GB | 5.08 | 5.06 | 4.3 | 8.1 | no | no | no | Apache-2.0 |
| Qwen3-ASR-1.7B | 2.0B | 2.2 GB | 3.23 | 4.25 | 2.5 | 4.1 | no | yes | yes + prompt | Apache-2.0 |
| Qwen3-ASR-0.6B | 782M | 850 MB | 4.23 | 6.80 | 5.3 | 9.7 | no | yes | yes + prompt | Apache-2.0 |
| Voxtral-Mini-3B-2507 | 4.7B | 5.0 GB | 3.89 | 4.71 | 0.6 | 1.1 | no | | | Apache-2.0 |

¹ The catalog's `timestamps` capability is false for Canary; verify in transcribe.cpp before ruling it out.

English-only models that would beat these for English (parakeet-unified-en-0.6b 3.99, canary-qwen-2.5b 3.58) don't help: our meetings switch between German and English.

## Assessment

- **parakeet-ultra is the default candidate.** Best German WER among the fast models (4.58), the same speed and size as the Parakeet v3 the author already knows from Handy, word timestamps (needed to merge tracks and map diarization), language detection, and vocabulary boosting. At ~13× real time on CPU, one hour of one track takes ~4.5 minutes of CPU time; both tracks ~9 minutes. Transcribing progressively during the meeting hides almost all of that.
- **parakeet-tdt-0.6b-v3** is the fallback and comparison baseline (the model Handy and AutoDoc both use on Windows).
- **canary-1b-v2** has slightly better German (4.46) but no timestamps in the catalog and is ~40% slower. Worth one test.
- **canary-180m-flash** (218 MB, ~22× real time) is the low-spec option: small download, still usable WER.
- **Whisper large-v3(-turbo)** has comparable WER and supports a context prompt, but at 1–1.4× real time on CPU it is only practical with a GPU. Whisper is also known to hallucinate on silence, which matters for a mostly silent "Me" track (unverified here; the Parakeet family has no autoregressive decoder and so doesn't loop the same way).
- **Qwen3-ASR-1.7B** has the best English and good German but is 5× slower than Parakeet and has no timestamps. Not for CPU.

## Cohere Transcribe 2, measured (2026-12-30)

Cohere released Transcribe 2 (2B) and Transcribe 2 Nano (450M) in December 2026 under Apache-2.0. Unlike the March model in the table above they have word timestamps (10 ms) and detect the language. transcribe.cpp 0.6.0 runs both, through the same calls flit already makes.

Measured with `flit transcribe --cpu=false --speakers --meeting …` on 19 test meetings (34,584 reference words; [testing/test-data.md](../testing/test-data.md)), Q8_0 files, engine 0.6.0, RX 7800 XT. WER, lower is better:

| Meetings | Parakeet Ultra | Cohere 2 Nano | Cohere 2 (2B) |
|---|---:|---:|---:|
| AMI, 3 meetings: Me / Them | 12.3 / 17.4% | 12.5 / 16.4% | **10.6 / 15.5%** |
| German synthetic, 4 meetings: Me / Them | 7.9 / 11.5% | 5.6 / 9.5% | **3.2 / 7.8%** |
| NOTSOFAR, 5-7 people, headset mix (6) | 35.9% | 33.1% | **32.1%** |
| NOTSOFAR, the same through a room microphone (6) | 38.0% | 37.4% | **35.0%** |
| All words pooled | 28.3% | 26.9% | **25.3%** |
| Meetings with fewer errors than Parakeet | | 18 of 19 | 19 of 19 |

NOTSOFAR's absolute figures are high because people talk over each other and one text stream can't hold both; compare the columns, not the rows.

Cost, `ami-IS1009a-5min` (Ryzen 7 5800X3D; CPU at Balanced: 50%, 4 threads; median of 3 interleaved runs, a game running in the background, so read them as ratios):

| | Parakeet Ultra | Cohere 2 Nano | Cohere 2 (2B) |
|---|---:|---:|---:|
| Download | 740 MB | 528 MB | 2,352 MB |
| CPU speed | 11.1× real time | **16.5×** | 4.2× |
| Worker's peak memory on CPU, with VAD and speaker model¹ | 1,560 MB | **828 MB** | 2,675 MB |
| Vulkan speed (one run, Me / Them) | 51 / 61× | **90 / 134×** | 50 / 99× |

¹ Parakeet with Sortformer, the Cohere models with Nemotron 3.

transcribe.cpp's own figures on a Ryzen 7 PRO 4750U, close to the work laptop, give the same order (35 s clip, CPU / Vulkan): Parakeet Ultra 11.6 / 21.8×, Nano 17.0 / 30.2×, 2B 4.6 / 9.2×. Not measured on the laptop itself.

### Loops in silence

When a whole chunk goes to the model, chunks with long silence (a "Me" track while others talk) made models repeat a phrase for the rest of the chunk:

- **Nano** looped on 4 mic tracks (German Me: 131% WER instead of 5.6%) and on a real recording. transcribe.cpp has no repetition stop for this family (`docs/models/cohere-v2.md`).
- **Parakeet Ultra** looped once, on engine 0.6.0 with Vulkan only: `ami-IS1009b` Me at 29:22, about 2,370 words of "you know" (169.5% WER instead of 11.0%). It repeats on every run and on the clip 28:20-30:40. Engine 0.6.0 on CPU and engine 0.4.2 on CPU and Vulkan don't do it. Cause unknown; not reported upstream yet.
- **2B**: none.

flit does two things about it (`internal/pipeline`):

1. **Long silences are left out** (`speechPieces`): only the stretches with speech, by the voice activity already computed, go to the model; silences of 2 s or more don't. This removed every loop above and didn't cost accuracy (Parakeet's Them: AMI 17.7 → 17.4%, German 12.1 → 11.5%). Alone it is not enough: Nano still looped for 231 words in `notsofar-32048-room`, where the noise counts as speech.
2. **A loop guard** (`loop.go`): a phrase of up to 20 words that comes at least 5 times in a row and makes up at least 16 words is a loop. The audio is redone in two halves, cut at a quiet point, at most twice over; if it still loops, the phrase is kept once. Somebody really saying one word 16 times in a row loses the repeats.

The guard, measured alone (silences sent, engine 0.6.0, Vulkan): Parakeet on `ami-IS1009b` Me 169.5 → 13.6% WER; the clip 2573 → about 200 words. With both, Nano on `notsofar-32048-room` 43.8 → 33.6%, no loop left.

### What Cohere 2 lacks

- **Custom vocabulary.** Parakeet takes the user's terms; the Cohere 2 port takes neither terms nor a prompt, so names and jargon can't be taught.
- **Languages:** 14 (German and English included) against 25.

### Making Nano the default: what flit would need (2026-12-30)

Read in the code and measured with engine 0.6.0, Vulkan, silence skipping and the loop guard. Built the same day ([ADR 0018](../decisions/0018-one-speech-model.md)), except keeping half-done recordings apart.

- **Loops:** the 19 meetings pass without one. Only `notsofar-32048-room` changed through the guard.
- **Language hint: leave it out.** Parakeet ignores the meeting language (same WER with the right hint, the wrong one or none on 4 meetings). Nano follows it: English audio marked German got worse, German audio marked English didn't. Without a hint (`language` empty) Nano was as good as with the right one on all 19 meetings.

| WER Them | right hint | wrong hint | no hint |
|---|---:|---:|---:|
| Nano, `ami-IS1009a-5min` (en) | 13.3% | 37.2% | 13.3% |
| Nano, `notsofar-32100` (en) | 35.0% | 38.5% | 35.0% |
| Nano, `de-synth-4spk` (de) | 6.4% | 6.4% | 6.4% |

- **Names and vocabulary.** 148 occurrences of proper names in 13 English meetings: Parakeet writes 76 correctly, Parakeet given exactly these names as vocabulary 82, Nano without any 81. Most misses are overlapping speech, not spelling. Mostly common English names; German and unusual names are not covered.
- flit itself passes little vocabulary: `Config.Vocabulary` has no setting in the window. In practice it is the user's first and last name and, with voice recognition on, the known people (`App.vocabulary`). Downstream only the `@you` marks in summaries need the name spelled exactly (`mentionsAny`, `internal/summary/cues.go`).
- **Word times** are there and good enough for speaker labels (97.4 / 100 / 94.9 / 99.3% of words right by group, Parakeet 97.6 / 100 / 95.0 / 99.1%).
- **Gaps in the code:** the worker drops the engine's "output truncated" status when there is partial text (`worker_windows.go`, `Transcribe`), so a loop the guard doesn't recognise would lose the rest of the piece silently; `live.json` compares `Meta.Model`, which is empty for "the default", so a recording half done before the default changes would mix two models.

### The other languages (2026-12-30)

Seven clips each of FLEURS' test split joined with 0.6 s pauses (1-2 minutes, read speech), Nano without a hint, Vulkan. A check that they work through flit's pipeline, too little audio to rank languages:

| ar | el | es | fr | it | nl | pl | pt | vi | ja | ko | zh |
|---|---|---|---|---|---|---|---|---|---|---|---|
| 13.3% | 10.3% | 1.8% | 4.8% | 0.6% | 6.7% | 8.1% | 5.8% | 5.9% | 15.0% | 2.3% | 5.1% |

WER; characters for ja, ko, zh. Two languages in turns, clip by clip: French/Spanish 3.6%, Japanese/Korean 4.8%, so a switch within a chunk is followed.

- **Chinese and Japanese without a hint have no word times**: the engine splits words at spaces, so a sentence is one "word". flit runs such a piece again with `ja` or `zh`.
- **With that hint the engine's word list leaves out characters** (punctuation, rare kanji such as 敵). flit's transcript is built from the words, so `completeWords` puts the missing text back; the result is the same text as the one-pass run.

### Limits of this measurement

The German set is read audiobook speech, which any of these models may have seen in training. There are no real German meetings with references, no mixed German/English, and vocabulary boosting wasn't part of the comparison.

## Mixed German/English

German workplace meetings switch languages mid-sentence and use English terms in German sentences. Unknown so far:

- whether Parakeet v3/ultra with `language = "de"` writes English terms correctly, and whether `language` auto-detect per chunk does better;
- whether vocabulary boosting with English terms works under `language = "de"`.

These are part of the experiment plan in [long-form-chunking.md](long-form-chunking.md#experiment-plan).

## Other model roles we need

| Role | Model | Size | Notes |
|---|---|---:|---|
| VAD | silero-vad-v6.2 (F32) | ~1 MB | MIT. For pause-aligned chunking and for skipping silence |
| Diarization | diar_streaming_sortformer_4spk-v2.1 (Q8_0) | 139 MB | NVIDIA Open Model License; ≤ 4 speakers. See [diarization.md](diarization.md) |
| Language ID | lang-id-voxlingua107-ecapa | 45 MB | Only if we auto-detect per chunk with a model that can't |

## Distribution

Models are downloaded on first use from Hugging Face (`handy-computer/<id>-gguf`, pinned revision, SHA-256 per file, as Handy's catalog lists them), not bundled. Licenses: Parakeet and Canary CC-BY-4.0 (attribution in the app's about/licenses page), orukeet CC-BY-SA-4.0, Sortformer NVIDIA Open Model License (read before shipping).
