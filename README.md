# Witter Writer

A voice-first writing notebook, as an open-source demo. Speak or type into the chapter you are working on. A language model keeps your dictation in that chapter, files the tangents where they belong, collects your to-dos and answers questions about your project.

> "Oh, in chapter 1 Felix needs to return the cake bowl."

While you dictate chapter 5, that sentence becomes a note on chapter 1 and the rest stays in chapter 5.

Website: <https://witterwriter.com>

**Status:** early software. It runs entirely on your own machine. The hosted trial has ended, and there is no hosted service.

## What it does

- **Files asides.** Prose stays in the active chapter. A remark about another chapter becomes a note there. A job to do becomes a to-do.
- **Answers questions** about your project ("What did I decide about Felix's brother?") and shows where the answer came from. Spoken questions get a spoken answer.
- **Keeps everything you said.** Your recordings and text are never modified. Every line on the page links back to the input that produced it.
- **Runs locally.** Speech to text (Whisper), text to speech (Kokoro) and the language model can all run on your computer, so nothing has to leave it.
- **Exports** your work as Word, EPUB, HTML, Markdown, plain text or a zip.

It is a secretary, not a ghostwriter. It writes prose only when you ask.

## How it works

Everything is stored in layers on disk, under `data/users/<user>/`:

| Layer | Directory | Contents |
|---|---|---|
| 0 | `layer0_raw/` | Raw input: audio (Opus) and text. Never modified. |
| 1 | `layer1_transcripts/` | Whisper transcripts as Markdown, and spoken answers. |
| 2 | `layer2_events/events.jsonl` | Append-only list of what was done with each input: `append_prose`, `add_note`, `add_todo`, `query`. |
| 3 | `layer3_live/` | The Markdown documents you read, rebuilt from layer 2 plus the seed files. |

Each routed block in layer 3 carries a hidden `<!-- ev:<event_id> -->` marker, so any line traces back to its event and then to your original recording or text. Click a block in the UI to see its source in the **Layers** tab.

```
browser mic/text ─▶ /api/capture ─▶ layer 0 (ffmpeg → ogg) ─▶ Whisper ─▶ layer 1
                                                                            │
                     LLM router (JSON): append_prose / add_note / add_todo / query
                                                                            │
              per-user lock: append layer 2 ─▶ rebuild layer 3     query ─▶ answer
                                                                            │
                                                voice input? ─▶ Kokoro ─▶ spoken reply
```

## Quickstart

You need:

- [Go](https://go.dev/dl/) 1.26 or newer and [`ffmpeg`](https://ffmpeg.org/download.html).
- [Docker](https://docs.docker.com/get-docker/), which runs the two speech services: [whisper.cpp](https://github.com/ggml-org/whisper.cpp) for speech to text and [Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI) for the spoken answers.
- A language model, for example through [Ollama](https://ollama.com) (see below).

An example, with Ollama already installed:

```sh
git clone https://github.com/timchurchard/witter-writer.git && cd witter-writer

ollama pull mistral-nemo                      # or any chat model you prefer
OLLAMA_CONTEXT_LENGTH=16384 ollama serve &    # skip if Ollama already runs as a service

cp .env.example .env                          # defaults point at Ollama on localhost
docker compose up -d --build                  # whisper.cpp on :8081, Kokoro on :8880
go run ./cmd/server                           # the app on http://127.0.0.1:8080
```

If your Ollama runs on another machine, set `LLM_BASE_URL=http://<host>:11434/v1` and `LLM_MODEL=<model name>` in `.env`.

The first Whisper start downloads the `base.en` model (about 150 MB). Set `WHISPER_MODEL=small.en` for better accuracy.

Open <http://127.0.0.1:8080>, pick a user in the top bar (each gets a sample project with Felix, Odile and a short outline), open a document, then record or type. Recording needs `localhost` or HTTPS.

## Choosing a language model

The app talks to any server with an OpenAI-style `/v1/chat/completions` API.

### Ollama

[Ollama](https://ollama.com) runs open models on your own machine. Pull a model with `ollama pull <name>` (see the [model library](https://ollama.com/library)), then point the app at it:

```env
LLM_PROVIDER=ollama
LLM_BASE_URL=http://localhost:11434/v1
LLM_API_KEY=ollama
LLM_MODEL=mistral-nemo:latest
```

- **Context window.** Ollama's `/v1` endpoint cannot set the context window per request, and its default is small, so long chapters can be silently cut off. Start the server with `OLLAMA_CONTEXT_LENGTH=16384`.
- **Model choice.** Prefer a general instruct model: coder models route prose poorly.
- **Reasoning models** (for example `gemma4`) think before they answer, which can make each capture take minutes. Add `LLM_EFFORT=none` to turn the thinking off, and raise `REQUEST_TIMEOUT_SEC` (default 60) if your hardware is slow.
- **Speed.** Check that Ollama is using your GPU: `ollama ps` shows how much of the model is on `GPU` and how much on `CPU`. A model running mostly on the CPU can take several minutes for one capture. A smaller model, or a smaller quantisation, is usually the fix.

### LM Studio

Not yet supported. LM Studio's server rejects the `response_format: json_object` option the router sends, so it needs a small change first. Tracked in the issues.

### OpenAI

```env
LLM_PROVIDER=openai
LLM_BASE_URL=https://api.openai.com/v1
LLM_API_KEY=sk-...
LLM_MODEL=<a chat model you can use>
```

Your recordings stay local, but the text of each capture and the chapter being worked on are sent to OpenAI, under its terms. `.env` is gitignored. Never commit a real key.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `LISTEN_ADDR` | `127.0.0.1:8080` | Bind address. Keep it on loopback. |
| `DATA_DIR` | `./data` | Where your notes, recordings and transcripts are stored. |
| `LLM_PROVIDER`, `LLM_BASE_URL`, `LLM_API_KEY`, `LLM_MODEL` | Ollama on localhost | The language model. |
| `LLM_EFFORT` | empty | `none`, `low`, `medium` or `high`. Use `none` to switch off thinking in reasoning models. |
| `REQUEST_TIMEOUT_SEC` | `60` | Time limit for each API request. Raise it for slow models. |
| `WHISPER_URL`, `WHISPER_MODE` | `http://localhost:8081`, `inference` | `inference` is whisper.cpp's `/inference`. `openai` is `/v1/audio/transcriptions`. |
| `KOKORO_URL`, `KOKORO_VOICE`, `KOKORO_FORMAT` | `http://localhost:8880/v1`, `af_heart`, `mp3` | Text to speech (`mp3` or `opus`). |
| `FFMPEG_BIN` | `ffmpeg` | The ffmpeg binary. |
| `ALLOWED_HOSTS` | empty | Extra `Host` names accepted besides `localhost`, `127.0.0.1` and `::1`. |

To run everything in containers: `docker compose --profile app up -d --build`.

## Security

This is a single-user-machine tool. The user selector in the UI is **not authentication**: it only separates workspaces. The server refuses to start on a non-loopback address, refuses cross-site requests and unexpected `Host` names, and Docker Compose publishes ports on loopback only. Do not expose it to a network. If you want to reach it from your phone, use a trusted private network or a VPN, and read the code first.

## Development

```sh
go vet ./... && go test ./... -race
```

## Known limits

- Layer 2 is append-only. Undo is planned, not built.
- Query answers use the active document, the outline and the to-dos only.
- Browsers may block autoplay of the spoken answer until you have interacted with the page. The player is always shown.

## Licence

Copyright (C) 2026 Timothy Churchard.

Witter Writer is free software under the [GNU Affero General Public License, version 3](LICENSE) or, at your option, any later version. If you run a modified version as a service for other people, the AGPL requires you to offer them its source code.

Contributions are welcome under the terms in [CONTRIBUTING.md](CONTRIBUTING.md).
