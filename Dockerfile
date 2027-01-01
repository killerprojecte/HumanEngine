# syntax=docker/dockerfile:1
# Pure V2 Go host + WASM builtin plugins + static Nuxt SPA.
# Zero Node.js process or runtime dependency in the production image.
FROM golang:1.27.3-trixie AS go-toolchain
FROM node:24.22.1-trixie-slim AS build
COPY --from=go-toolchain /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
WORKDIR /src
RUN apt-get update && apt-get install -y --no-install-recommends python3 make g++ ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY . .
RUN test "$(uname -m)" = x86_64 && npm ci
RUN ./node_modules/.bin/nuxt generate \
    && test -s .output/public/index.html && test -s .output/public/200.html \
    && test -d .output/public/_nuxt && test ! -e .output/public/api \
    && test ! -e .output/server && test ! -e data
RUN make -C backend native-icu-build
RUN python3 backend/scripts/prepare-sqlite-vec.py --repository /src
RUN mkdir -p /out && cd backend && . .native-build/icu/env.sh \
    && sh packaging/runtime-preview/build-host.sh external-only /out/humanengine
RUN make -C backend wasm-distribution-packages DISTRIBUTION_PLUGIN_DIR=/out/plugins
RUN mkdir -p /out/licenses /out/lib \
    && cp node_modules/@img/sharp-libvips-linux-x64/lib/libvips-cpp.so.8.18.7 /out/lib/ \
    && cp -a backend/internal/imagecodec/distribution /out/licenses/imagecodec \
    && cp backend/native/icu/LICENSE /out/licenses/ICU-LICENSE \
    && cp backend/.native-build/icu/build.json /out/licenses/ICU-build.json \
    && cp backend/internal/vectorasset/LICENSE-MIT /out/licenses/sqlite-vec-LICENSE \
    && cp backend/internal/vectorasset/manifest.json /out/licenses/sqlite-vec-manifest.json \
    && cp package-lock.json /out/licenses/dependency-lock.json \
    && sha256sum /out/humanengine /out/lib/* > /out/artifact-sha256.txt

FROM debian:trixie-slim AS runtime
ARG SOURCE_REVISION=unknown
LABEL org.opencontainers.image.revision=$SOURCE_REVISION
RUN apt-get update && apt-get install -y --no-install-recommends libstdc++6 libgomp1 ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd -g 1000 node && useradd -u 1000 -g node -m -s /bin/sh node
ENV HOST=0.0.0.0 PORT=3000 \
    HUMANENGINE_DB=/app/data/humanengine.sqlite HUMANENGINE_LOG_DIR=/app/data/logs \
    HUMANENGINE_RECOVERY_AUTHORITY_DIRECTORY=/app/authority
WORKDIR /app
COPY --from=build /out /opt/humanengine
COPY --from=build /src/.output/public /opt/humanengine/ui
RUN mkdir -p /app/data/media /app/data/logs /app/authority /app/plugins \
    && chown -R node:node /app/data /app/authority /app/plugins
USER node
EXPOSE 3000
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=15s --timeout=5s --start-period=45s --retries=4 \
  CMD ["/opt/humanengine/humanengine", "--healthcheck"]
ENTRYPOINT ["/opt/humanengine/humanengine"]
CMD ["--runtime", "--database", "/app/data/humanengine.sqlite", "--authority", "/app/authority", "--listen", "0.0.0.0:3000", "--plugin-root", "/app/plugins", "--packaged-plugin-root", "/opt/humanengine/plugins", "--ui-root", "/opt/humanengine/ui", "--image-library", "/opt/humanengine/lib/libvips-cpp.so.8.18.7"]
