# Builds and checks VKS Terminal for vCenter, with podman, npm and shellcheck (macOS or Linux).
# Go runs in a container pinned by digest, without network access (the modules are vendored).
VERSION := $(shell cat VERSION)
IMAGE ?= vks-terminal-vcenter
GO_IMAGE := docker.io/library/golang:1.27.5@sha256:6db9523eb7ed8157357b9730693b4f860d7b087b22b3beda68c31f222a90f3c4
GO := podman run --rm --network none -e GOTOOLCHAIN=local -e GOFLAGS=-mod=vendor -v "$(CURDIR)/server:/src:ro,z" -w /src $(GO_IMAGE)

.PHONY: all check check-server check-web check-scripts web image test-image package

all: check image

check: check-server check-web check-scripts

check-server:
	$(GO) sh -c 'test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; exit 1; }; go vet ./... && go test ./...'

check-web: web/node_modules
	cd web && npm run check

check-scripts:
	shellcheck install/vks-terminal-vcenter.sh package/build package/test server/third-party

web/node_modules: web/package-lock.json
	cd web && npm ci --no-fund --no-audit
	touch $@

# The page, into server/internal/webui/dist, which the server embeds.
web: web/node_modules
	cd web && npm run build

# The server's image, vks-terminal-vcenter:<VERSION>.
image: web
	podman build --timestamp 0 --build-arg VERSION=$(VERSION) --build-arg GO_IMAGE=$(GO_IMAGE) \
		-t $(IMAGE):$(VERSION) -f Containerfile .

# Checks the image: its version, and the licences of the third-party software in it.
test-image:
	test "$$(podman run --rm $(IMAGE):$(VERSION) version)" = "$(VERSION)"
	c=$$(podman create $(IMAGE):$(VERSION)); files=$$(podman export $$c | tar -t); podman container rm $$c > /dev/null; \
	for f in LICENSE NOTICE third-party/README third-party/go/LICENSE third-party/golang.org/x/net/LICENSE third-party/page.txt; do \
		echo "$$files" | grep -qx "usr/share/doc/vks-terminal-vcenter/$$f" || { echo "the image lacks $$f" >&2; exit 1; }; \
	done
	@echo "test-image: ok"

# The Supervisor Service file, for a pushed image: make package IMAGE_REF=<repository>@sha256:<digest>
package:
	@test -n "$(IMAGE_REF)" || { echo "set IMAGE_REF to the pushed image's digest reference" >&2; exit 2; }
	mkdir -p dist
	package/build $(IMAGE_REF) $(VERSION) > dist/vks-terminal-vcenter-$(VERSION).yml
	@echo dist/vks-terminal-vcenter-$(VERSION).yml
