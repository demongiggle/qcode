APP := qcode
VERSION ?= $(shell sh ./scripts/version.sh)
GO ?= go
AGG ?= agg
BUILD_FLAGS := -trimpath -ldflags=-s\ -w\ -X\ main.version=$(VERSION)

.PHONY: build test release clean demo-record demo-gif manual

build:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build $(BUILD_FLAGS) -o bin/$(APP) ./cmd/qcode

test:
	$(GO) test ./...

demo-record: build
	python3 scripts/record-demo.py

# Requires agg (https://github.com/asciinema/agg). Keep the demo in an
# explicit color theme so ANSI colors render consistently on every refresh.
# Font size 24 renders the 120-column cast at 1763px wide, roughly 2x the
# README display width, so text stays sharp when downscaled or shown on
# Retina displays instead of being upscaled from a small source. The
# 20 fps cap halves the 200ms frame holds a 10 fps cap produces.
demo-gif:
	$(AGG) --theme monokai --font-size 24 --fps-cap 20 --idle-time-limit 1 docs/assets/demo.cast docs/assets/demo.gif

release:
	VERSION=$(VERSION) ./scripts/build-all.sh

manual:
	python3 docs/manual/generate_manual.py

clean:
	rm -rf bin dist
