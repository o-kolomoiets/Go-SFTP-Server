GO            ?= go
GOLANGCI_LINT ?= golangci-lint
TOOL          := $(GO) tool -modfile=tools/go.mod

.PHONY: all build gui gui-packages gui-macos test faults interop bench lint fmt tidy vuln staticcheck generate clean

all: lint test build

build: ## Build bin/gosftpd
	$(GO) build -trimpath -o bin/gosftpd ./cmd/gosftpd

# gosftpd-gui needs CGO and the Qt 6 development files (qt6-base-dev on
# Debian and Ubuntu, qt6-qtbase-devel on Fedora); its first build takes
# minutes. Run it with --gosftpd bin/gosftpd.
gui: build ## Build bin/gosftpd-gui, the desktop GUI (ADR 0013)
	cd gui && GOGC=50 $(GO) build -trimpath -o ../bin/gosftpd-gui ./cmd/gosftpd-gui

# The deb, rpm (Fedora, EL 9 with EPEL) and Arch packages of gosftpd-gui,
# into out/gui: built from a clean clone of HEAD in pinned containers, as
# a release builds them (ADR 0013). Needs docker; a cold run takes half an
# hour.
gui-packages: ## Build the GUI's Linux packages into out/gui
	packaging/gui/build.sh

# The GUI's macOS app for Apple silicon in a .dmg, with its own gosftpd and
# Qt's frameworks, ad-hoc signed (ADR 0013). Runs on macOS with Xcode 26.
gui-macos: ## Build the GUI's macOS app into out/gui-macos (on macOS)
	packaging/gui/macos/build.sh

test: ## Run unit tests with the race detector, also of gui/
	$(GO) test -race -shuffle=on -count=1 ./...
	cd gui && $(GO) test -race -shuffle=on -count=1 ./...

# Every statement of the server panics once, while the server is used
# (ADR 0016). Only on Linux; takes 16 minutes on four CPUs, or less with
# FAULTS as a regular expression for the functions: make faults FAULTS=vfs.Table
faults: FAULTS ?= .
faults: ## Check that a panic ends no more than it may
	FAULTS='$(FAULTS)' $(GO) test -count=1 -timeout=60m -v -run='^TestFaults$$' ./test/faults

interop: ## OpenSSH sftp/scp/ssh against a fresh build
	test/interop/run.sh

# W1-W4 of ROADMAP §8.6 against OpenSSH's internal-sftp, into out/bench
# (docs/benchmarks.md). Needs docker with compose; takes half an hour.
bench: ## Benchmarks against OpenSSH, into out/bench
	test/bench/run.sh

lint: ## gofmt, go vet, golangci-lint, actionlint
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then echo "$$unformatted"; exit 1; fi
	$(GO) vet ./...
	$(GOLANGCI_LINT) run ./...
	cd gui && $(GO) vet ./... && $(GOLANGCI_LINT) run ./...
	$(TOOL) actionlint

fmt: ## Apply gofumpt and goimports
	$(GOLANGCI_LINT) fmt ./...

tidy: ## Tidy the three modules
	$(GO) mod tidy
	cd tools && $(GO) mod tidy
	cd gui && $(GO) mod tidy

vuln: ## Scan the three modules for known vulnerabilities
	$(TOOL) govulncheck ./...
	cd tools && $(GO) tool govulncheck tool
	cd gui && $(GO) tool -modfile=../tools/go.mod govulncheck ./...

staticcheck: ## Run staticcheck standalone (also runs inside golangci-lint)
	$(TOOL) staticcheck ./...

# The files a release adds to the binary, into out/ (ignored by git): the
# GoReleaser before hook and the release's generate job run this (ADR 0012).
# SOURCE_DATE_EPOCH, the commit time, dates the man pages. go-licenses
# reports the linux/amd64 build on every host (GOOS=linux GOARCH=amd64: on
# darwin go-landlock and psx would drop out, and on arm64, riscv64 or 386
# golang.org/x/sys would be listed as golang.org/x/sys/unix) and needs
# GOROOT to tell the standard library apart. go tool -n builds it for this
# host and prints its path: go tool would build it for GOOS and GOARCH.
# go-licenses exits 0 for a license it cannot classify, so "License:
# Unknown" fails here. It skips the Go standard library and runtime, which
# every binary links in statically (BSD-3-Clause): the last entry is theirs,
# with the LICENSE of the Go that builds.
generate: ## Man pages, completions, THIRD_PARTY_LICENSES and the image's empty directories into out/
	SOURCE_DATE_EPOCH="$$(git log -1 --format=%ct)" $(GO) generate ./...
	licenses="$$($(TOOL) -n go-licenses)" && GOOS=linux GOARCH=amd64 GOROOT="$$($(GO) env GOROOT)" "$$licenses" report ./cmd/gosftpd \
		--ignore github.com/o-kolomoiets/go-sftp-server \
		--template=packaging/third_party_licenses.tpl > out/THIRD_PARTY_LICENSES
	! grep -qx 'License: Unknown' out/THIRD_PARTY_LICENSES || \
		{ echo 'out/THIRD_PARTY_LICENSES: go-licenses could not classify a license ("License: Unknown")' >&2; exit 1; }
	{ printf '\n%s\nGo standard library and runtime %s\nLicense: BSD-3-Clause\n\n' \
		================================================================================ "$$($(GO) env GOVERSION)" && \
		cat "$$($(GO) env GOROOT)/LICENSE"; } >> out/THIRD_PARTY_LICENSES
	mkdir -p out/docker/empty out/docker/home-root/home

clean:
	rm -rf bin/ dist/ out/ coverage/
