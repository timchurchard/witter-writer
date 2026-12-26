# whisper.cpp HTTP server (CPU), built from a pinned tag.
# Serves POST /inference on :8081. The ggml model is downloaded on first start
# into the /models volume.
FROM debian:bookworm-slim AS build
ARG WHISPER_REF=v1.9.6
RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential cmake git ca-certificates && rm -rf /var/lib/apt/lists/*
RUN git clone --depth 1 --branch ${WHISPER_REF} https://github.com/ggml-org/whisper.cpp /src
WORKDIR /src
RUN cmake -B build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
      -DWHISPER_BUILD_TESTS=OFF \
 && cmake --build build -j"$(nproc)" --target whisper-server

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      libgomp1 curl ca-certificates && rm -rf /var/lib/apt/lists/* \
 && useradd --create-home --uid 10001 whisper && mkdir /models && chown whisper /models
COPY --from=build /src/build/bin/whisper-server /usr/local/bin/whisper-server
COPY entrypoint.sh /entrypoint.sh
USER whisper
ENV WHISPER_MODEL=base.en WHISPER_LANG=en WHISPER_THREADS=4
VOLUME /models
EXPOSE 8081
ENTRYPOINT ["/entrypoint.sh"]
