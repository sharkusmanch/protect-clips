# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# The only place that names the rclone version. CI takes the rclone for the tests from here too.
FROM rclone/rclone:1.76.1@sha256:62dae32d3bf7a5d665b6bdb184ae8a154f94a4ef3481de0172d9f25768166134 AS rclone-image
FROM scratch AS rclone
COPY --from=rclone-image /usr/local/bin/rclone /rclone

FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /protect-clips ./cmd/protect-clips

# Nothing but two static binaries and the CA certificates.
FROM scratch
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=rclone /rclone /usr/local/bin/rclone
COPY --from=builder /protect-clips /usr/local/bin/protect-clips
ENV PATH=/usr/local/bin HOME=/tmp
USER 10000:10000
ENTRYPOINT ["protect-clips"]
