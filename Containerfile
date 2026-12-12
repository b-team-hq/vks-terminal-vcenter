# The server's image: one static binary, with the page built in (make web first; make image does).
ARG GO_IMAGE
FROM ${GO_IMAGE} AS build
ARG VERSION=dev
WORKDIR /src
COPY server/ .
RUN CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-mod=vendor \
    go build -trimpath -ldflags "-s -w -buildid= -X main.version=${VERSION}" -o /out/vks-terminal-vcenter ./cmd/vks-terminal-vcenter
RUN sh third-party /out/third-party

FROM scratch
ARG VERSION=dev
LABEL org.opencontainers.image.title="VKS Terminal for vCenter" \
      org.opencontainers.image.source="https://github.com/b-team-hq/vks-terminal-vcenter" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/vks-terminal-vcenter /vks-terminal-vcenter
COPY LICENSE NOTICE /usr/share/doc/vks-terminal-vcenter/
COPY --from=build /out/third-party /usr/share/doc/vks-terminal-vcenter/third-party
USER 1000:1000
EXPOSE 8443
ENTRYPOINT ["/vks-terminal-vcenter"]
