BINARY  := filebasement
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
IMAGE   ?= ghcr.io/filebasement/filebasement:$(VERSION)

.PHONY: help
help: ## Show the available targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

.PHONY: build
build: ## Build the static binary into ./bin
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/$(BINARY) .

.PHONY: run
run: ## Run locally against ./data
	DATA_DIR=$${DATA_DIR:-data} PORT=$${PORT:-8080} go run .

.PHONY: test
test: ## Run the test suite
	go test -race ./...

.PHONY: vet
vet: ## Static checks
	go vet ./...

.PHONY: fmt
fmt: ## Format the Go sources
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*')

.PHONY: docker
docker: ## Build the container image
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .

.PHONY: clean
clean: ## Remove build output
	rm -rf bin
