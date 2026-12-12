# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

# Checks the install script, with shellcheck.
#
#   make check  shellcheck, and the script's usage

.PHONY: check

check:
	shellcheck install-vks-terminal
	./install-vks-terminal --help >/dev/null
