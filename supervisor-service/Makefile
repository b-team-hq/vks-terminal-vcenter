# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

# Builds and tests the Supervisor Service, with ytt.
#
#   make release IMAGE=<repository>@sha256:<digest>
#                  dist/supervisor-service.yaml, the Supervisor Service file for that image, which
#                  a vSphere administrator adds to vCenter (the install script does). ytt writes it
#                  only once everything renders, so a failed build leaves no file
#   make test      renders the templates as the Supervisor would, with test/values.yaml, and
#                  compares them with test/expected.yaml; the same with directAddress set
#                  (test/values-direct.yaml, test/expected-direct.yaml), and checks that an
#                  address that is not one is refused; then checks the build renders
#   make expected  writes both expected files anew, after an intended change: review their diff
#
# The version is the project's, in ../VERSION. ytt checks the values and the version.

YTT ?= ytt
VERSION := $(shell cat ../VERSION)
# The templates in config/ as data named config/<file>, which the Package carries inline.
CONFIG_AS_DATA = $(foreach f,$(notdir $(wildcard config/*.yaml)),\
  --file-mark '$(f):type=data' --file-mark '$(f):path=config/$(f)')
BUILD = $(YTT) -f build/ -f config/ $(CONFIG_AS_DATA) -v version=$(VERSION)
RENDER = $(YTT) -f config/ -f test/values.yaml
RENDER_DIRECT = $(RENDER) -f test/values-direct.yaml
TEST_IMAGE = registry.example.com/vks-terminal-vcenter@sha256:$(shell printf '%064d' 0)

.PHONY: release test expected

release:
	$(if $(IMAGE),,$(error set IMAGE to the pushed image's digest reference))
	$(BUILD) -v image=$(IMAGE) --output-files dist/

test:
	$(RENDER) | diff -u test/expected.yaml -
	$(RENDER_DIRECT) | diff -u test/expected-direct.yaml -
	! $(RENDER) -v 'directAddress=https://terminal.example.com/"' > /dev/null 2>&1
	$(BUILD) -v image=$(TEST_IMAGE) > /dev/null
	@echo "test: ok"

expected:
	$(RENDER) > test/expected.yaml
	$(RENDER_DIRECT) > test/expected-direct.yaml
