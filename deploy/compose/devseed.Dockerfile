# The development seed (apps/core/cmd/devseed). It has an image of its own, so that a tool that
# writes fake credit is never in the Core image. The build context is apps/core.

FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -trimpath -ldflags="-s -w" -o /out/devseed ./cmd/devseed

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/devseed /devseed
USER nonroot:nonroot
ENTRYPOINT ["/devseed"]
