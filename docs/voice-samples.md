# Voice samples

Open the app, pick **chapter_05.md** in the sidebar, click **Record**, read one
sample at a normal pace, then click **Stop**. Check the Activity feed and the
Layers tab afterwards. Start each sample from a fresh page state if you want
clean results; the order below also works as one continuous session.

Seed cast: **Felix** (new baker), **Odile** (head baker), **Marta** (owner).

## 1. Plain dictation (expect: one `append_prose` to Chapter 5)

> Felix tied the last box with string and checked the address one more time.
> The street was empty, and the only sound was the rain tapping on the
> awning. He pulled his collar up and stepped out into the dark.

## 2. Prose with an out-of-order aside (expect: prose to Chapter 5, note on Chapter 1)

> Felix reached the gate and stopped, rain running off the brim of his hat.
> Oh, in chapter one, Felix needs to return the cake bowl to Marta.
> He knocked twice and waited for someone to answer.

The aside must not appear in the Chapter 5 text.

## 3. Todo (expect: `add_todo`, shows in todos.md)

> Remind me to check the timeline between chapter three and chapter five.

## 4. Question, spoken answer (expect: answer text plus audio that plays)

> What's in the outline for chapter three?

## 5. Creative question (expect: a suggestion, labelled as one)

> What should Felix do next?

## 6. Everything at once (expect: prose, note, todo, answer, in that order)

> Odile stood in the doorway with her arms folded, watching Felix load the
> van. Note for chapter three: the cellar key should be a different colour of
> iron than the lock. Also add a todo to decide who owns the cellar. And
> what did Odile say to Felix in chapter one?

## 7. Recognition stress test (names and unusual words)

> Odile and Marta argued about the cellar. Felix, holding a baguette and a
> bag of rye flour, said nothing at all.

If a name comes out wrong, check the transcript in the Layers tab. Whisper
`base.en` mishears names more often than `small.en`; set `WHISPER_MODEL=small.en`
and restart the `whisper` service to compare.

## Self-test without a microphone

`scripts/voice-selftest.sh` speaks these samples with Kokoro, sends the audio
through the real capture endpoint (ffmpeg, Whisper, router) and prints the
transcript next to the original text.
