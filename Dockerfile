# The berth binary as an image. The Helm chart runs it as `berth provisioner`.
#   docker build -t berth:dev .
ARG GO_VERSION=1.27
FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/Marble-rnd/berth/internal/cli.Version=${VERSION}" -o /berth ./cmd/berth

FROM gcr.io/distroless/static-debian12:nonroot
# links the package to the repository (and, on GHCR, lets it inherit the repository's visibility)
LABEL org.opencontainers.image.source="https://github.com/Marble-rnd/berth" \
      org.opencontainers.image.description="berth: the provisioner for self-service namespaces (berth provisioner)" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /berth /berth
USER 65532:65532
ENTRYPOINT ["/berth"]
CMD ["provisioner"]
