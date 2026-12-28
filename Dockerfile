# The release build embeds the checked-in console. No Node runtime is needed.
FROM golang:1.26-bookworm AS build
WORKDIR /src
ARG GOPROXY=https://proxy.golang.org
ENV GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY assets/brand ./assets/brand
COPY cmd/feathergate ./cmd/feathergate
COPY internal ./internal
COPY web ./web
COPY release.json ./
COPY scripts/compile-linux.sh ./scripts/
RUN STATIC=1 GOFLAGS="-tags=netgo,osusergo,sqlite_omit_load_extension" \
    bash scripts/compile-linux.sh . /out/bin/feathergate && \
    ln -s feathergate /out/bin/gateway && \
    install -d -o 65532 -g 65532 -m 0700 /out/data

# Retain the builder's own notices for the libraries and CA bundle.
RUN mkdir -p /out/notices && \
    cp /usr/share/doc/libc6/copyright /out/notices/libc6-copyright && \
    cp /usr/share/doc/ca-certificates/copyright /out/notices/ca-certificates-copyright && \
    cp /usr/share/doc/libgcc-$(gcc -dumpversion | cut -d. -f1)-dev/copyright /out/notices/libgcc-copyright && \
    cp /usr/share/common-licenses/LGPL-2.1 /usr/share/common-licenses/GPL-2 /usr/share/common-licenses/GPL-3 /out/notices/

FROM scratch
COPY --from=build /out/notices/ /usr/share/doc/feathergate/
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/doc/feathergate/
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/bin/ /
COPY --from=build --chown=65532:65532 /out/data /data
ENV GATEWAY_DB=/data/gateway.db GATEWAY_LISTEN=0.0.0.0:8080 TMPDIR=/data
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/feathergate"]
CMD ["serve"]
