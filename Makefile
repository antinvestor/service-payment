# Service-specific configuration
SERVICE_NAME := payment
APP_DIRS     := apps/default apps/billing apps/checkout apps/ledger apps/integrations/airtel apps/integrations/mpesa apps/integrations/mtn apps/integrations/pawapay apps/integrations/dodo apps/integrations/paysafe

# Bootstrap: download shared Makefile.common if missing
ifeq (,$(wildcard .tmp/Makefile.common))
  $(shell mkdir -p .tmp && curl -sSfL https://raw.githubusercontent.com/antinvestor/common/main/Makefile.common -o .tmp/Makefile.common)
endif

include .tmp/Makefile.common

# Dart proto modules — each gets its own buf.gen.dart.<module>.yaml so that
# generation is scoped to a single module and dart packages don't leak each
# other's types. See proto/buf.gen.dart.*.yaml.
DART_MODULES := payment ledger billing

.PHONY: proto-generate-dart
proto-generate-dart: $(BIN)/buf ## Regenerate the per-module dart SDKs
	@if [ ! -d "$(PROTO_DIR)" ]; then exit 0; fi
	@# Wipe each module's lib/src/v1/ before regen so cross-module files
	@# left behind by older unscoped runs are removed. Each module's
	@# own .pb.dart is then re-emitted by the per-module buf generate
	@# below. (Proto paths here are flat — proto/<m>/v1/<m>.proto —
	@# so all three dart packages place their files in lib/src/v1/.)
	@for m in $(DART_MODULES); do \
		rm -rf sdk/dart/$$m/lib/src/v1; \
	done
	@for m in $(DART_MODULES); do \
		echo "==> dart $$m"; \
		(cd $(PROTO_DIR) && buf generate --template buf.gen.dart.$$m.yaml $$m); \
	done

.PHONY: proto-generate-checkout
proto-generate-checkout: $(BIN)/buf ## Regenerate checkout Go stubs locally
	@(cd $(PROTO_DIR) && buf generate --template buf.gen.checkout.yaml --path payment/checkout)

.PHONY: proto-generate-billing-collection
proto-generate-billing-collection: $(BIN)/buf ## Regenerate billing collection Go stubs locally
	@(cd $(PROTO_DIR) && buf generate --template buf.gen.billing.collection.yaml --path billing/collection)

# Wire dart generation into the standard proto-generate pipeline.
proto-generate: proto-generate-dart proto-generate-checkout proto-generate-billing-collection

format: ## Format Go files (used by pre-commit hook)
	gofmt -w .

# Browser walks need Node 18+ with the playwright package (axe-core is
# optional: the one-tap walk runs it when it resolves). When they are not
# installed globally, point NODE_PATH at a node_modules that has them, and
# CHROME_PATH at an installed Chrome if Playwright's own browser is missing:
#   NODE_PATH=/path/to/node_modules CHROME_PATH=/usr/bin/google-chrome make checkout-onetap-browser-test
# SCREENSHOT_DIR picks where screenshots go; BASE_URL reuses a running preview.
.PHONY: checkout-browser-test
checkout-browser-test: ## Browser tests + screenshots of the hosted checkout (needs Node + Playwright)
	node apps/checkout/tests/browser/checkout.browser.mjs

.PHONY: checkout-onetap-browser-test
checkout-onetap-browser-test: ## One-tap pay page walk: decision table, tap counts, keyboard, axe, screenshots (needs Node + Playwright)
	node apps/checkout/tests/browser/onetap.browser.mjs
