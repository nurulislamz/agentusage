MODULE      := github.com/nurulislamz/agentusage
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT_HASH := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE  := $(shell date +%Y-%m-%dT%H:%M:%S%z)
LDFLAGS     := -s -w -X $(MODULE)/cmd.Version=$(VERSION) -X $(MODULE)/cmd.CommitHash=$(COMMIT_HASH) -X $(MODULE)/cmd.BuildDate=$(BUILD_DATE)
BIN         := $(HOME)/.local/bin
DOCKER_RUN  := docker run --rm -it -v $(HOME)/.config/agentusage:/home/agentusage/.config/agentusage -v $(HOME)/.local/state/agentusage:/home/agentusage/.local/state/agentusage

.PHONY: all help deps tidy fmt vet lint test test-verbose run serve daemon box box-list box-rm test-scripts build install uninstall docker-build docker-run-serve docker-run-daemon clean

all: clean lint test build

help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

deps: ## Download Go modules
	go mod download
	go mod verify

tidy: ## Tidy go.mod
	go mod tidy

fmt: ## Format the Go code
	go fmt ./...

vet: ## Run go vet
	go vet ./...

lint: ## Run golangci-lint, if it is installed
	@if command -v golangci-lint >/dev/null; then golangci-lint run ./...; else echo "Warning: golangci-lint not found, skipping."; fi

test: ## Run all tests with the race detector and coverage
	go test -race -coverprofile=coverage.out -covermode=atomic ./...

test-verbose: ## Run all tests with verbose output
	go test -v -race ./...

test-scripts: ## Test the box script
	@./scripts/box_test.sh

build: deps ## Build bin/agentusage
	go build -ldflags "$(LDFLAGS)" -o bin/agentusage .
	ln -sf agentusage bin/agu

run: ## Run the terminal dashboard
	go run .

daemon: ## Run the daemon in the foreground
	go run . daemon run $(ARGS)

install: build ## Install to ~/.local/bin and set up the daemon service
	install -D -m 755 bin/agentusage $(BIN)/agentusage
	ln -sf agentusage $(BIN)/agu
	@$(BIN)/agentusage daemon install
	@systemctl --user try-restart agentusage-serve.service 2>/dev/null || true

uninstall: ## Remove the daemon service and the binary
	@$(BIN)/agentusage daemon uninstall 2>/dev/null || true
	rm -f $(BIN)/agentusage $(BIN)/agu

serve: build ## Rebuild, install and restart the web dashboard: make serve ARGS="--listen 127.0.0.1:8088"
	install -D -m 755 bin/agentusage $(BIN)/agentusage
	@systemctl --user try-restart agentusage-telemetry.service 2>/dev/null || true
	-@$(BIN)/agentusage serve --stop
	@$(BIN)/agentusage serve --detach $(ARGS)

# The words after box, box-list and box-rm are arguments, not targets.
ifneq ($(filter box box-list box-rm,$(MAKECMDGOALS)),)
  BOX_ARGS := $(filter-out box box-list box-rm,$(MAKECMDGOALS))
  .PHONY: $(BOX_ARGS)
  $(BOX_ARGS):
	@:
endif

box: ## Create a box, and install its launcher: make box agent-box NAME=work
	@./scripts/box.sh add $(BOX_ARGS) $(NAME)

box-list: ## List boxes: make box-list [agent-box]
	@./scripts/box.sh list $(BOX_ARGS)

box-rm: ## Remove a box: make box-rm agent-box NAME=work
	@./scripts/box.sh rm $(BOX_ARGS) $(NAME)

docker-build: ## Build the Docker image
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT_HASH=$(COMMIT_HASH) --build-arg BUILD_DATE=$(BUILD_DATE) -t agentusage:latest .

docker-run-serve: ## Run the web dashboard in Docker, on this computer only
	$(DOCKER_RUN) -p 127.0.0.1:8080:8080 -e AGENTUSAGE_SERVE_TOKEN agentusage:latest serve --listen :8080 --no-open --allow-public

docker-run-daemon: ## Run the daemon in Docker
	$(DOCKER_RUN) agentusage:latest daemon run

clean: ## Remove what was built
	@rm -rf bin dist coverage.out
