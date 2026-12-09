VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
BUILD_DATE ?= $(shell date -u '+%Y-%m-%d_%H:%M:%S')
LDFLAGS := -X github.com/kazysgurskas/argocd-diff/internal/version.Version=$(VERSION) \
           -X github.com/kazysgurskas/argocd-diff/internal/version.GitCommit=$(GIT_COMMIT) \
           -X github.com/kazysgurskas/argocd-diff/internal/version.BuildDate=$(BUILD_DATE)

.PHONY: build
build:
	go build -ldflags "$(LDFLAGS)" -o bin/argocd-diff cmd/argocd-diff/main.go

.PHONY: install
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/argocd-diff

.PHONY: fmt
fmt:
	gofmt -w .

.PHONY: lint
lint:
	go vet ./...
	golangci-lint run ./...

.PHONY: test
test:
	go test -race ./...

.PHONY: clean
clean:
	rm -rf bin/

DOCKER_ARCH ?= $(shell go env GOARCH)

.PHONY: docker
docker: ## Build an image for this machine, from a binary in the directory layout that GoReleaser uses
	CGO_ENABLED=0 GOOS=linux GOARCH=$(DOCKER_ARCH) go build -ldflags "$(LDFLAGS)" -o bin/docker/linux/$(DOCKER_ARCH)/argocd-diff ./cmd/argocd-diff
	docker build --platform linux/$(DOCKER_ARCH) -f Dockerfile -t argocd-diff:$(VERSION) bin/docker

.PHONY: smoke
smoke: build ## Hydrate and diff the example in test/smoke/
	./test/smoke/run.sh

.PHONY: bench
bench: ## Run the Go benchmarks
	go test -run '^$$' -bench . -benchmem ./...

.PHONY: bench-tools
bench-tools: ## Time argocd-diff against argocd-diff-preview and argo-diff, see test/bench/
	./test/bench/run.sh
