#!/bin/sh
set -eu
model="/models/ggml-${WHISPER_MODEL}.bin"
if [ ! -s "$model" ]; then
  echo "downloading ggml-${WHISPER_MODEL}.bin ..."
  curl -fL --retry 3 -o "$model.part" \
    "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-${WHISPER_MODEL}.bin"
  mv "$model.part" "$model"
fi
exec whisper-server --host 0.0.0.0 --port 8081 -m "$model" \
  -l "${WHISPER_LANG}" -t "${WHISPER_THREADS}" "$@"
