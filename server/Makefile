# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

# Checks the server and builds its image, with podman (macOS or Linux). Go runs in a container
# pinned by digest, without network access: the modules are vendored.
#
#   make check       gofmt, go vet and the tests
#   make image       the image vks-terminal-vcenter:<version>, with the page built in (it builds the
#                    page first, with ../plugin's Makefile)
#   make test-image  checks the image: its version, and a licence for everything in it
#   make check-setup KUBECTL=... [HELPER=...]
#                    the setup script's tests (internal/toolbox), with that kubectl, and with that
#                    build of the toolbox image's vks-terminal-kubeconfig (vks-terminal-toolbox) if given:
#                    make check skips the ones that need kubectl, as the Go image has none
#   make check-shell SHELL_PROGRAM=... DTACH=...
#                    runs the shell's command (internal/toolbox) with that build of the toolbox image's
#                    vks-terminal-shell (vks-terminal-toolbox) and that dtach, on a pseudo-terminal: make
#                    check skips it, as the Go image has neither
#
# The version is the project's, in ../VERSION.

VERSION := $(shell cat ../VERSION)
IMAGE ?= vks-terminal-vcenter
GO_IMAGE := docker.io/library/golang:1.27.5@sha256:6db9523eb7ed8157357b9730693b4f860d7b087b22b3beda68c31f222a90f3c4
# Go in its container, on this folder (read-only), without network access.
GO_RUN := podman run --rm --network none -e GOTOOLCHAIN=local -e GOFLAGS=-mod=vendor -v "$(CURDIR):/src:ro,z" -w /src
GO := $(GO_RUN) $(GO_IMAGE)
# check-setup's vks-terminal-kubeconfig, if HELPER names one.
comma := ,
HELPER_RUN := $(if $(HELPER),-v "$(abspath $(HELPER)):/pod/helper/vks-terminal-kubeconfig:ro$(comma)z" -e VKS_TERMINAL_KUBECONFIG=/pod/helper/vks-terminal-kubeconfig)
# The vendored modules: the image must carry each one's licence.
MODULES := $(shell sed -n 's/^# \([^ ]*\) .*/\1/p' vendor/modules.txt)
LICENSES := LICENSE NOTICE go/LICENSE page/THIRD-PARTY.txt $(addsuffix /LICENSE,$(MODULES))

.PHONY: check check-setup check-shell image test-image

check:
	$(GO) sh -euc 'files=$$(gofmt -l cmd internal); [ -z "$$files" ] || { echo "gofmt: format $$files" >&2; exit 1; }; go vet ./...; go test -count=1 ./...'

check-setup:
	test -x "$(KUBECTL)"
	$(GO_RUN) -v "$(abspath $(KUBECTL)):/pod/bin/kubectl:ro,z" $(HELPER_RUN) \
	  $(GO_IMAGE) sh -euc 'PATH=/pod/bin:$$PATH go test -count=1 -v -run "^TestSetupScript" ./internal/toolbox'

check-shell:
	test -x "$(SHELL_PROGRAM)" && test -x "$(DTACH)"
	$(GO_RUN) -v "$(abspath $(SHELL_PROGRAM)):/pod/bin/vks-terminal-shell:ro,z" -v "$(abspath $(DTACH)):/pod/bin/dtach:ro,z" \
	  -e VKS_TERMINAL_SHELL=/pod/bin/vks-terminal-shell $(GO_IMAGE) \
	  sh -euc 'PATH=/pod/bin:$$PATH go test -race -count=1 -v -run "^TestShellProgram" ./internal/toolbox'

image:
	$(MAKE) -C ../plugin
	podman build --timestamp 0 --build-arg VERSION=$(VERSION) --build-arg GO_IMAGE=$(GO_IMAGE) \
	  --build-context page=../plugin/dist --build-context repository=.. \
	  -t $(IMAGE):$(VERSION) -f build/Containerfile .

test-image:
	test "$$(podman run --rm $(IMAGE):$(VERSION) version)" = "$(VERSION)"
	c=$$(podman create $(IMAGE):$(VERSION)); files=$$(podman export $$c | tar -t); podman container rm $$c >/dev/null; \
	for f in $(LICENSES); do \
	  echo "$$files" | grep -qx "licenses/$$f" || { echo "the image lacks licenses/$$f" >&2; exit 1; }; \
	done
	@echo "test-image: ok ($(VERSION), licences for Go, $(MODULES) and the page)"
