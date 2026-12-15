# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

# Checks the installer and builds it for every system a release has it for, with podman (macOS or
# Linux). Go runs in a container pinned by digest, without network access: the installer uses Go's
# standard library only, so there are no modules to fetch or to vendor.
#
#   make check       gofmt, go vet (for Linux, macOS and Windows) and the unit tests
#   make build       dist/install-vks-terminal_<system>_<machine>, one for each of TARGETS, with the
#                    licences of what is in it built in; and dist/test/, the same, built for the
#                    tests: their waits between tries take no time
#   make test-build  checks this machine's build: its version, and its licences
#   make test        runs this machine's build, whole, against a fake vCenter on this machine
#                    (../test/installer): needs python3 and openssl
#
# The version is the project's, in ../VERSION.

VERSION := $(shell cat ../VERSION)
NAME := install-vks-terminal
GO_IMAGE := docker.io/library/golang:1.27.5@sha256:6db9523eb7ed8157357b9730693b4f860d7b087b22b3beda68c31f222a90f3c4
# Go in its container, without network access, and with no way to fetch a module or another Go.
GO_RUN := podman run --rm --network none -e GOTOOLCHAIN=local -e GOPROXY=off -e GOFLAGS=-mod=readonly
# What a release has the installer for: Go's name for the system and the machine, then the file's
# ending, which is what uname -s and uname -m say there (so that one command downloads the right one).
TARGETS := linux/amd64/Linux_x86_64 linux/arm64/Linux_aarch64 darwin/arm64/Darwin_arm64 darwin/amd64/Darwin_x86_64 windows/amd64/Windows_x86_64.exe
# The same bytes from the same source: no paths, no build ID, no version control stamp.
BUILD := CGO_ENABLED=0 go build -trimpath -buildvcs=false
LDFLAGS := -s -w -buildid= -X main.version=$(VERSION)
# This machine's build.
THIS := $(NAME)_$(shell uname -s)_$(shell uname -m)

.PHONY: check build test-build test

check:
	$(GO_RUN) -v "$(CURDIR):/src:ro,z" -w /src $(GO_IMAGE) sh -euc ' \
	  files=$$(gofmt -l cmd internal); [ -z "$$files" ] || { echo "gofmt: format $$files" >&2; exit 1; }; \
	  for system in linux darwin windows; do GOOS=$$system go vet ./...; done; \
	  go test -count=1 ./...'

# The build works on a copy, to which it adds the licences that go into the installer: this
# project's, and Go's, whose standard library and runtime are in it.
build:
	mkdir -p dist/test
	$(GO_RUN) -v "$(CURDIR)/..:/repository:ro,z" -v "$(CURDIR)/dist:/out:z" $(GO_IMAGE) sh -euc ' \
	  mkdir /build && cd /build && cp -r /repository/installer/cmd /repository/installer/internal /repository/installer/go.mod .; \
	  licenses=cmd/$(NAME)/licenses; mkdir $$licenses/go; \
	  cp /repository/LICENSE /repository/NOTICE $$licenses/; cp /usr/local/go/LICENSE /usr/local/go/PATENTS $$licenses/go/; \
	  for target in $(TARGETS); do \
	    system=$${target%%/*}; rest=$${target#*/}; machine=$${rest%%/*}; file=$(NAME)_$${rest#*/}; \
	    GOOS=$$system GOARCH=$$machine $(BUILD) -ldflags "$(LDFLAGS)" -o /out/$$file ./cmd/$(NAME); \
	    GOOS=$$system GOARCH=$$machine $(BUILD) -ldflags "$(LDFLAGS) -X main.noWait=1" -o /out/test/$$file ./cmd/$(NAME); \
	  done'

test-build:
	test "$$(dist/$(THIS) --version)" = "$(NAME) $(VERSION)"
	for f in LICENSE NOTICE go/LICENSE go/PATENTS; do \
	  dist/$(THIS) --licenses | grep -qx "==> licenses/$$f" || { echo "$(THIS) lacks licenses/$$f" >&2; exit 1; }; \
	done
	@echo "test-build: ok ($(THIS) $(VERSION), with this project's licence and Go's)"

test:
	INSTALL_VKS_TERMINAL="$(CURDIR)/dist/test/$(THIS)" SHELLS=go python3 ../test/installer/test_installer.py
