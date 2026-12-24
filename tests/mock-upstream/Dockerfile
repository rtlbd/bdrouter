# Mock upstream for development and tests only. It is never deployed.
# The build context is the tests/ directory, which holds the Go module:
#   docker build -f tests/mock-upstream/Dockerfile tests
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
# The package needs nothing but the standard library, so no module is downloaded.
COPY go.mod go.su[m] ./
COPY mock-upstream ./mock-upstream
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mock-upstream ./mock-upstream/cmd/mock-upstream

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/mock-upstream /mock-upstream
USER nonroot:nonroot
EXPOSE 8080
# There is no HEALTHCHECK here, because the forward command has no HTTP endpoint.
# Compose defines it for the serve command: ["CMD", "/mock-upstream", "healthcheck"].
ENTRYPOINT ["/mock-upstream"]
CMD ["serve"]
