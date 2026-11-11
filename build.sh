#!/usr/bin/env bash
set -euo pipefail

# CrowdDJ Build Script (WSL / Linux)
# Compiles Windows GUI binary using MinGW-w64 GCC and CGO
# Usage:
#   ./build.sh          # Build Windows GUI executable into ./crowddj.exe
#   ./build.sh win      # Build Windows GUI executable into ./crowddj.exe
#   ./build.sh test     # Run unit tests
#   ./build.sh clean    # Clean build outputs

TARGET="${1:-win}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_OUTPUT="$ROOT_DIR/crowddj.exe"

# Ensure asdf, brew, and local go tools are in PATH
for dir in "/home/linuxbrew/.linuxbrew/bin" "/home/linuxbrew/.linuxbrew/sbin" "$HOME/.asdf/shims" "$HOME/.asdf/bin" "$HOME/go/bin" "/usr/local/go/bin"; do
    if [ -d "$dir" ] && [[ ":$PATH:" != *":$dir:"* ]]; then
        export PATH="$dir:$PATH"
    fi
done

run_test() {
    echo "==> Running unit tests in WSL..."
    CGO_ENABLED=1 go test -v ./...
    echo "✓ All tests passed!"
}

build_win() {
    echo "==> Building Windows GUI executable (MinGW CGO)..."
    if ! command -v x86_64-w64-mingw32-gcc &>/dev/null; then
        echo "Error: x86_64-w64-mingw32-gcc cross-compiler not found in WSL PATH."
        exit 1
    fi

    local core_syso="$ROOT_DIR/cmd/crowddj/rsrc_windows_amd64.syso"
    if command -v x86_64-w64-mingw32-windres &>/dev/null && [ -f "$ROOT_DIR/assets/icon.ico" ]; then
        echo "==> Compiling Windows icon resources (.syso)..."
        local rc_file="$ROOT_DIR/cmd/crowddj/icon.rc"
        echo 'IDI_ICON1 ICON "../../assets/icon.ico"' > "$rc_file"
        (cd "$ROOT_DIR/cmd/crowddj" && x86_64-w64-mingw32-windres icon.rc -O coff -o "$core_syso")
        rm -f "$rc_file"
        trap 'rm -f "$ROOT_DIR/cmd/crowddj/rsrc_windows_amd64.syso"' RETURN
    fi

    if [ -f "$BIN_OUTPUT" ]; then
        rm -f "$BIN_OUTPUT.old" 2>/dev/null || true
        mv -f "$BIN_OUTPUT" "$BIN_OUTPUT.old" 2>/dev/null || true
    fi

    CC=x86_64-w64-mingw32-gcc \
    CGO_ENABLED=1 \
    GOOS=windows \
    GOARCH=amd64 \
        go build -trimpath \
        -ldflags="-H windowsgui -s -w -extldflags '-static-libgcc'" \
        -o "$BIN_OUTPUT" \
        ./cmd/crowddj

    rm -f "$BIN_OUTPUT.old" "$core_syso" 2>/dev/null || true
    trap - RETURN

    echo "✓ Successfully built $BIN_OUTPUT"
}

case "$TARGET" in
    win|all)
        build_win
        ;;
    test)
        run_test
        ;;
    clean)
        echo "==> Cleaning build artifacts..."
        rm -f "$BIN_OUTPUT"
        echo "✓ Clean complete."
        ;;
    *)
        echo "Unknown target: $TARGET (use: win, test, clean)"
        exit 1
        ;;
esac
