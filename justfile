# typos development tasks.
#
# This file names commands; CLAUDE.md holds the reasons. Keep it that way.

set shell := ["bash", "-euo", "pipefail", "-c"]

# List the recipes.
default:
    @just --list

# gofmt, writing.
format:
    gofmt -w .

# gofmt without writing.
format-check:
    @test -z "$(gofmt -l .)" || { gofmt -l .; echo "gofmt: the files above need formatting"; exit 1; }

# go vet.
check:
    go vet ./...

# golangci-lint.
lint:
    golangci-lint run

# go test.
test *ARGS:
    go test ./... {{ARGS}}

# The Nix package, tests included, into ./result.
build:
    nix build

# Everything CI runs, in CI's order.
ci: format-check check lint (test "-race") build
