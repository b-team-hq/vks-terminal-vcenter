# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

# Builds and checks the vSphere Client page, with npm (Node.js 22.14 or later).
#
#   make        dist/: index.html, app.js, app.css, icon.png, and THIRD-PARTY.txt with the licences
#               of the bundled packages. The server's image embeds it (../server, make image).
#   make check  the TypeScript type check
#   make test   builds the page and tests it in Chrome, with a made-up server and vSphere Client

.PHONY: build check test

build: node_modules
	npm run build

check: node_modules
	npm run check

test: build
	npm test

# The packages exactly as package-lock.json pins them, without running their install scripts:
# esbuild finds its binary in its platform package without one.
node_modules: package-lock.json
	npm ci --ignore-scripts --no-fund --no-audit
	touch $@
