.PHONY: build test lint run

build:
	go build -ldflags "-X main.version=$$(git describe --tags --always --dirty)" -o bin/blog-comment ./cmd/blog-comment

# -p 1：多个包共用一个测试库并各自 TRUNCATE，必须串行
test:
	go test -race -p 1 ./...

lint:
	go vet ./...
	golangci-lint run

run:
	go run ./cmd/blog-comment serve
