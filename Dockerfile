FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS scout-build

WORKDIR /src
COPY --chown=0:0 go.mod go.sum ./
RUN go mod download

COPY --chown=0:0 agent ./agent
COPY --chown=0:0 cmd ./cmd
COPY --chown=0:0 internal ./internal
COPY --chown=0:0 middleware ./middleware
COPY --chown=0:0 browse.go context.go engine.go errors.go group.go keypress.go lifecycle.go middleware.go options.go page.go page_fetch.go recorder.go selection.go selection_all.go table.go urlvalidator.go util.go ./

ARG TARGETOS
ARG TARGETARCH
ARG SCOUT_VERSION=dev
ARG SCOUT_COMMIT=none
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build \
    -trimpath \
    -ldflags "-s -w -X main.version=$SCOUT_VERSION -X main.commit=$SCOUT_COMMIT" \
    -o /scout ./cmd/scout

# Only the browser's own folder is taken from its image. That image is Debian
# plus the libraries below, rebuilt on its own schedule, so its system packages
# can lag behind Debian's security updates.
FROM chromedp/headless-shell:stable@sha256:4e0b5aa7371da0f37d5aec4287254ee074753ad220a25206332a11459ae2e0b0 AS browser

FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        libexpat1=2.9.0-1~deb13u1 \
        libfontconfig1=2.15.0-2.3 \
        libgbm1=25.0.7-2+deb13u1 \
        libnspr4=2:4.36-1 \
        libnss3=2:3.110-1+deb13u5 \
        libuuid1=2.41.5-0+deb13u1 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=browser /headless-shell /headless-shell
ENV LANG=en-US.UTF-8
ENV PATH=/headless-shell:$PATH

LABEL org.opencontainers.image.source="https://github.com/klarlabs-studio/scout"
LABEL org.opencontainers.image.description="AI-powered browser automation MCP server"
LABEL org.opencontainers.image.authors="Klarlabs Studio"
LABEL org.opencontainers.image.licenses="MIT"
LABEL maintainer="Klarlabs Studio"
LABEL io.modelcontextprotocol.server.name="io.github.klarlabs-studio/scout"

# The image runtime blocks Chromium's user-namespace sandbox. Keep Scout and
# Chromium unprivileged, and disable Chromium's sandbox only in this container.
RUN groupadd --system scout \
    && useradd --system --gid scout --home-dir /home/scout --create-home --shell /usr/sbin/nologin scout \
    && mkdir -p /home/scout/.cache \
    && chown -R scout:scout /home/scout

ENV HOME=/home/scout
ENV SCOUT_CHROME_NO_SANDBOX=1

COPY --from=scout-build --chown=scout:scout /scout /usr/local/bin/scout
USER scout

ENTRYPOINT ["scout"]
CMD ["mcp", "serve"]
