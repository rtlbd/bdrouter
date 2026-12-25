# BDRouter Core: one static binary on a minimal base image, run as a non-root user.
# The build context is apps/core:
#   docker build -f deploy/docker/core.Dockerfile apps/core

FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -trimpath -ldflags="-s -w" -o /out/bdrouter ./cmd/bdrouter
RUN mkdir /out/audit

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/bdrouter /usr/local/bin/bdrouter
# A new volume that is mounted here belongs to the user below. It keeps the exported heads of the
# audit chain (AUDIT_HEAD_FILE).
COPY --from=build --chown=nonroot:nonroot /out/audit /var/lib/bdrouter/audit
# The defaults of the binary listen on the loopback interface, which a container cannot publish.
# Which of these ports are published is decided where the container is run.
ENV INFERENCE_LISTEN_ADDR=:8080 \
    MANAGEMENT_LISTEN_ADDR=:8081 \
    ADMIN_LISTEN_ADDR=:8082 \
    INTERNAL_LISTEN_ADDR=:9090
EXPOSE 8080 8081 8082 9090
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/bdrouter"]
CMD ["serve"]
