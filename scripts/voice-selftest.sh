#!/usr/bin/env bash
# Speak sample sentences with Kokoro, send the audio through the app's capture
# endpoint (ffmpeg -> Whisper -> router) and compare the transcript with the
# original text. Needs: the app, whisper and kokoro running, plus curl, python3.
#
#   scripts/voice-selftest.sh [user]     # default user: selftest
set -euo pipefail

APP=${APP_URL:-http://127.0.0.1:8080}
KOKORO=${KOKORO_URL:-http://127.0.0.1:8880/v1}
VOICE=${KOKORO_VOICE:-af_heart}
USER_ID=${1:-selftest}
OUT=$(mktemp -d)
trap 'rm -rf "$OUT"' EXIT

samples=(
  "Felix tied the last box with string and checked the address one more time. The street was empty, and the only sound was the rain tapping on the awning."
  "Felix reached the gate and stopped. Oh, in chapter one, Felix needs to return the cake bowl to Marta. He knocked twice and waited for someone to answer."
  "Remind me to check the timeline between chapter three and chapter five."
  "What's in the outline for chapter three?"
  "Odile and Marta argued about the cellar. Felix, holding a baguette and a bag of rye flour, said nothing at all."
)

i=0
for text in "${samples[@]}"; do
  i=$((i + 1))
  python3 - "$text" "$VOICE" >"$OUT/req$i.json" <<'PY'
import json, sys
print(json.dumps({"model": "kokoro", "input": sys.argv[1], "voice": sys.argv[2], "response_format": "mp3"}))
PY
  curl -fsS -X POST "$KOKORO/audio/speech" -H 'Content-Type: application/json' \
    -d @"$OUT/req$i.json" -o "$OUT/s$i.mp3"
  curl -fsS -X POST "$APP/api/capture" -H "X-User-ID: $USER_ID" \
    -F active_context=book/chapter_05.md -F "audio=@$OUT/s$i.mp3" >"$OUT/resp$i.json"
  python3 - "$i" "$text" "$OUT/resp$i.json" <<'PY'
import json, sys, re
n, spoken, path = sys.argv[1], sys.argv[2], sys.argv[3]
r = json.load(open(path))
norm = lambda s: re.sub(r"[^a-z0-9 ]", "", s.lower()).split()
a, b = norm(spoken), norm(r["transcript"])
# word error rate by edit distance
d = list(range(len(b) + 1))
for x in a:
    prev, d[0] = d[0], d[0] + 1
    for j, y in enumerate(b, 1):
        prev, d[j] = d[j], min(d[j] + 1, d[j - 1] + 1, prev + (x != y))
wer = d[-1] / max(len(a), 1)
print(f"\n=== sample {n}  (word error rate {wer:.0%}) ===")
print("spoken:    ", spoken)
print("heard:     ", r["transcript"])
for act in r["actions"]:
    print(f"  -> {act['type']:<13} {act.get('target_doc',''):<22} {act['text']}")
for ans in r["answers"]:
    print(f"  -> answer: {ans['text']}  [audio: {ans.get('audio_id') or 'none'}]")
for w in r["warnings"]:
    print("  !!", w)
PY
done
echo
echo "Done. Inspect user '$USER_ID' in the UI (switch user is limited to default/alice/bob; use: scripts/voice-selftest.sh alice)."
