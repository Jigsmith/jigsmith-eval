# EXHIBIT_DIR and EXHIBIT_EVAL_ADAPTER are the names from before the rename.
.PHONY: build test adapter pi integration smoke

build:
	go build -trimpath -o bin/jigsmith-eval ./cmd/jigsmith-eval

test:
	go test -short ./...
	go vet ./...

# Explicit opt-ins. Building the CLI and running its unit tests require only Go.
adapter:
	sh scripts/build-adapter.sh "$(or $(JIGSMITH_DIR),$(EXHIBIT_DIR))"

pi:
	sh scripts/install-pi.sh

JIGSMITH_EVAL_ADAPTER ?= $(or $(EXHIBIT_EVAL_ADAPTER),$(CURDIR)/bin/jigsmith-eval-adapter)
PI_BIN ?= $(CURDIR)/bin/pi-bolt/pi
export JIGSMITH_EVAL_ADAPTER PI_BIN

integration:
	@command -v "$$JIGSMITH_EVAL_ADAPTER" >/dev/null || { echo 'Build the adapter with make adapter or set JIGSMITH_EVAL_ADAPTER.' >&2; exit 1; }
	@command -v "$$PI_BIN" >/dev/null || { echo 'Install Pi Bolt with make pi or set PI_BIN.' >&2; exit 1; }
	go test -count=1 ./...

smoke: build
	bin/jigsmith-eval run -chromium off evals/smoke/suite.yaml
