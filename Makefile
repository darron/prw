.PHONY: build build-example check test race vet lint fmt fuzz fuzz-sustained vuln test-release smoke smoke-launchd

BUILD_REVISION ?=
BUILD_STATE ?= unknown
PRW_BUILD_FLAGS =
ifneq ($(strip $(BUILD_REVISION)),)
PRW_BUILD_FLAGS += -ldflags="-X main.buildRevision=$(BUILD_REVISION) -X main.buildState=$(BUILD_STATE)"
endif

build:
	mkdir -p bin
	go build $(PRW_BUILD_FLAGS) -o bin/prw ./cmd/prw

build-example:
	mkdir -p bin
	go build -o bin/watch ./examples/watch

test:
	go test ./...

test-release:
	python3 -m unittest discover -s scripts -p 'test_*.py'

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	golangci-lint fmt

lint:
	golangci-lint fmt --diff
	golangci-lint run ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...

FUZZ_TIME ?= 45s
FUZZ_PROCS ?= 2
fuzz:
	$(MAKE) fuzz-sustained FUZZ_TIME=5s

fuzz-sustained:
	GOMAXPROCS=$(FUZZ_PROCS) go test -run '^$$' -fuzz '^FuzzPullURL$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PROCS) ./cmd/prw

smoke: build
	./bin/prw version
	./bin/prw help
	./bin/prw config show --repo owner/repo --pr 42 --auth none

check: test vet lint test-release build-example smoke

smoke-launchd:
	python3 scripts/smoke_launchd.py
