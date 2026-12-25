# Compiled on the machine that builds, for the one that will run it. Both images are named by digest, so
# that the same commit gives the same program.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum main.go ./
COPY internal ./internal
ARG TARGETOS=linux
ARG TARGETARCH
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/extension . && mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
LABEL org.opencontainers.image.title="Temporary Build Servers" \
      org.opencontainers.image.description="Orders a server when a build of Servera waits, and deletes it before it costs another hour" \
      org.opencontainers.image.source=https://github.com/servera-build/extension-temporary-build-servers \
      org.opencontainers.image.version=$VERSION \
      org.opencontainers.image.licenses=Apache-2.0
COPY --from=build /out/extension /extension
# Owned by the user it runs as, so that an empty volume mounted here can be written to.
COPY --from=build --chown=nonroot:nonroot /data /data
VOLUME /data
ENTRYPOINT ["/extension"]
