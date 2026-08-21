# syntax=docker/dockerfile:1

# 在宿主架构上交叉编译，不走 QEMU
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
COPY third_party/go-mail/go.mod third_party/go-mail/go.sum ./third_party/go-mail/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/blog-comment ./cmd/blog-comment

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/senshinya/blog-comment"
COPY --from=build /out/blog-comment /blog-comment
COPY third_party/go-mail/LICENSE /licenses/go-mail/LICENSE
COPY third_party/go-mail/LICENSES /licenses/go-mail/LICENSES
EXPOSE 8080
ENTRYPOINT ["/blog-comment"]
CMD ["serve"]
