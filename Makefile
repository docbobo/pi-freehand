# Build signed Piglet binaries for this rig.
#
#   make                  # ./pig-freehand-gc (default)
#   make freehand-gc      # ./pig-freehand-gc
#   make all              # every <name>.yaml
#   make PIGLET=freehand-gc
#   make sync             # copy sibling extensions in and validate the Piglets
#   make test             # Go tests for every extension that has them
#   make clean
#
# Variables may come from the environment or the command line:
#   PIGLET           Piglet name, i.e. <name>.yaml (default: freehand-gc)
#   PIGLET_OUT       output path (default: ./pig-<PIGLET>)
#   PIG_SOURCE_ROOT  PiG source checkout (default: /home/admin/src/PiG)
#   PIGLET_KEY       signing key (default: ~/.pig/freehand.key)
#   PACK=upx         compress each Binary with UPX and re-sign it (Linux)
#   UPX_BIN          UPX executable used by PACK=upx (default: upx)
#   PIG              pig executable (default: pig)
#
# A native build compiles against the PiG source, so it needs a checkout of the
# PiG tag this binary reports; this PiG build is not a tagged release.
SHELL := /bin/sh

PIG ?= pig
PIGLET ?= freehand-gc
PIG_SOURCE_ROOT ?= /home/admin/src/PiG
PIGLET_KEY ?= $(HOME)/.pig/freehand.key
PIGLET_OUT ?= $(CURDIR)/pig-$(PIGLET)
PACK ?=
UPX_BIN ?= upx

MANIFEST := $(PIGLET).yaml
# freehand-base.yaml is shared source, not a shipped Binary.
PIGLETS := $(filter-out freehand-base,$(patsubst %.yaml,%,$(wildcard *.yaml)))

.DEFAULT_GOAL := build

.PHONY: all build check sync test bench clean $(PIGLETS)

all: $(PIGLETS)

# `make freehand-gc` builds that Piglet; `PIGLET=` also selects one.
$(PIGLETS):
	@$(MAKE) --no-print-directory PIGLET=$@ build

build: check
	rm -f "$(PIGLET_OUT)"
	PIG_SOURCE_ROOT="$(PIG_SOURCE_ROOT)" $(PIG) piglet build "$(MANIFEST)" \
		--format binary --out "$(PIGLET_OUT)" --sign-key "$(PIGLET_KEY)"
	@if [ "$(PACK)" = upx ]; then \
		PIG_SOURCE_ROOT="$(PIG_SOURCE_ROOT)" UPX_BIN="$(UPX_BIN)" scripts/pack-upx.sh \
			"$(PIGLET_OUT)" "$(PIGLET_OUT)" "$(PIGLET_KEY)"; \
	fi
	$(PIG) piglet verify "$(PIGLET_OUT)" --source "$(MANIFEST)"
	cd "$(dir $(PIGLET_OUT))" && sha256sum "$(notdir $(PIGLET_OUT))" > "$(notdir $(PIGLET_OUT)).sha256"
	@echo "checksum: $$(cat "$(PIGLET_OUT).sha256")"
	@echo "built $(PIGLET_OUT)"

check:
	@test -f "$(MANIFEST)" || { \
		echo "no Piglet at $(MANIFEST)" >&2; \
		echo "available: $(PIGLETS)" >&2; \
		exit 1; \
	}
	@test -d "$(PIG_SOURCE_ROOT)" || { \
		echo "no PiG checkout at $(PIG_SOURCE_ROOT); set PIG_SOURCE_ROOT" >&2; \
		exit 1; \
	}
	@test -f "$(PIGLET_KEY)" || { \
		echo "no signing key at $(PIGLET_KEY); run: pig piglet keygen $(PIGLET_KEY)" >&2; \
		exit 1; \
	}
	@PIG_SOURCE_ROOT="$(PIG_SOURCE_ROOT)" scripts/patch-pig.sh

sync:
	@scripts/sync-extensions.sh

test:
	@PIG_SOURCE_ROOT="$(PIG_SOURCE_ROOT)" scripts/test.sh

bench:
	@PIG_SOURCE_ROOT="$(PIG_SOURCE_ROOT)" scripts/bench.sh

clean:
	rm -f $(addprefix pig-,$(PIGLETS)) $(addprefix pig-,$(addsuffix .sha256,$(PIGLETS)))
