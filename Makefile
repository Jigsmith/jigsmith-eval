.PHONY: build test adapter pi integration smoke

build:
	go build -trimpath -o bin/exhibit-eval ./cmd/exhibit-eval

test:
	go test -short ./...
	go vet ./...

# Explicit opt-ins. Building the CLI and running its unit tests require only Go.
adapter:
	sh scripts/build-adapter.sh "$(EXHIBIT_DIR)"

pi:
	sh scripts/install-pi.sh

EXHIBIT_EVAL_ADAPTER ?= $(CURDIR)/bin/exhibit-eval-adapter
PI_BIN ?= $(CURDIR)/bin/pi-bolt/pi
export EXHIBIT_EVAL_ADAPTER PI_BIN

integration:
	@command -v "$$EXHIBIT_EVAL_ADAPTER" >/dev/null || { echo 'Build the adapter with make adapter or set EXHIBIT_EVAL_ADAPTER.' >&2; exit 1; }
	@command -v "$$PI_BIN" >/dev/null || { echo 'Install Pi Bolt with make pi or set PI_BIN.' >&2; exit 1; }
	go test -count=1 ./...

smoke: build
	bin/exhibit-eval run -chromium off evals/smoke/suite.yaml
