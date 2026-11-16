#!/usr/bin/env bash
set -euo pipefail

# CrowdDJ Build Script (WSL / Linux)
# Compiles Windows GUI binary using MinGW-w64 GCC and CGO
# Usage:
#   ./build.sh          # Build Windows GUI executable into ./build/bin/crowddj.exe
#   ./build.sh win      # Build Windows GUI executable into ./build/bin/crowddj.exe
#   ./build.sh test     # Run unit tests
#   ./build.sh clean    # Clean build outputs

TARGET="${1:-win}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_OUTPUT="$ROOT_DIR/build/bin/crowddj.exe"
DIST_DIR="$ROOT_DIR/dist"
VERSION="${VERSION:-0.0.1}"
VERSION="${VERSION#v}"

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

    mkdir -p "$(dirname "$BIN_OUTPUT")"
    if [ -f "$BIN_OUTPUT" ]; then
        rm -f "$BIN_OUTPUT.old" 2>/dev/null || true
        mv -f "$BIN_OUTPUT" "$BIN_OUTPUT.old" 2>/dev/null || true
    fi

    CC=x86_64-w64-mingw32-gcc \
    CGO_ENABLED=1 \
    GOOS=windows \
    GOARCH=amd64 \
        go build -trimpath \
        -ldflags="-H windowsgui -s -w -X github.com/mrpoundsign/CrowdDJ/internal/ui.AppVersion=v${VERSION} -extldflags '-static-libgcc'" \
        -o "$BIN_OUTPUT" \
        ./cmd/crowddj

    rm -f "$BIN_OUTPUT.old" "$core_syso" 2>/dev/null || true
    trap - RETURN

    echo "✓ Successfully built $BIN_OUTPUT"
}

build_installer() {
    build_win

    local installer_syso="$ROOT_DIR/cmd/installer/rsrc_windows_amd64.syso"
    if command -v x86_64-w64-mingw32-windres &>/dev/null && [ -f "$ROOT_DIR/assets/icon.ico" ]; then
        echo "==> Compiling installer icon resources (.syso)..."
        local rc_file="$ROOT_DIR/cmd/installer/icon.rc"
        echo 'IDI_ICON1 ICON "../../assets/icon.ico"' > "$rc_file"
        (cd "$ROOT_DIR/cmd/installer" && x86_64-w64-mingw32-windres icon.rc -O coff -o "$installer_syso")
        rm -f "$rc_file"
    fi

    echo "==> Staging Windows payload for setup installer..."
    local inst_payload_dir="$ROOT_DIR/cmd/installer/payload"
    mkdir -p "$inst_payload_dir" "$DIST_DIR"
    rm -f "$inst_payload_dir/crowddj-core"* "$inst_payload_dir/LICENSE" "$inst_payload_dir/FyneApp.toml"
    cp -f "$BIN_OUTPUT" "$inst_payload_dir/crowddj-core.exe"
    [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$inst_payload_dir/"
    [ -f "$ROOT_DIR/FyneApp.toml" ] && cp -f "$ROOT_DIR/FyneApp.toml" "$inst_payload_dir/"

    echo "==> Building Fyne GUI installer CrowdDJ-Setup.exe v${VERSION}..."
    CC=x86_64-w64-mingw32-gcc \
    CGO_ENABLED=1 \
    GOOS=windows \
    GOARCH=amd64 \
        go build -trimpath \
        -ldflags="-H windowsgui -s -w -X main.AppVersion=${VERSION} -extldflags '-static-libgcc'" \
        -o "$ROOT_DIR/CrowdDJ-Setup.exe" \
        ./cmd/installer

    # Also copy to dist with versioned name for release
    cp -f "$ROOT_DIR/CrowdDJ-Setup.exe" "$DIST_DIR/CrowdDJ-v${VERSION}-windows-amd64-setup.exe"

    rm -f "$inst_payload_dir/crowddj-core"* "$inst_payload_dir/LICENSE" "$inst_payload_dir/FyneApp.toml"
    rm -f "$installer_syso"

    echo "✓ Successfully built $ROOT_DIR/CrowdDJ-Setup.exe and $DIST_DIR/CrowdDJ-v${VERSION}-windows-amd64-setup.exe"
}

build_mac() {
    local arch
    arch="$(uname -m)"
    local goarch="arm64"
    if [ "$arch" = "x86_64" ]; then
        goarch="amd64"
    fi

    echo "==> Building CrowdDJ v${VERSION} (macOS ${goarch} CGO)..."
    CGO_ENABLED=1 GOOS=darwin GOARCH=${goarch} \
        go build -trimpath \
        -ldflags="-s -w -X github.com/mrpoundsign/CrowdDJ/internal/ui.AppVersion=v${VERSION}" \
        -o "$ROOT_DIR/crowddj" \
        ./cmd/crowddj
    chmod +x "$ROOT_DIR/crowddj"
    echo "✓ Built $ROOT_DIR/crowddj"
}

package_mac() {
    if [ ! -f "$ROOT_DIR/crowddj" ]; then
        build_mac
    fi

    local arch
    arch="$(uname -m)"
    local pkg_arch="arm64"
    if [ "$arch" = "x86_64" ]; then
        pkg_arch="amd64"
    fi

    mkdir -p "$DIST_DIR"
    local tar_file="$DIST_DIR/CrowdDJ-v${VERSION}-darwin-${pkg_arch}.tar.gz"
    echo "==> Packaging macOS (${pkg_arch}) CrowdDJ.app bundle into $tar_file..."
    rm -f "$tar_file"

    local staging="$ROOT_DIR/build/package_staging_mac"
    local app_dir="$staging/CrowdDJ.app"
    rm -rf "$staging"
    mkdir -p "$app_dir/Contents/MacOS" "$app_dir/Contents/Resources"

    cp "$ROOT_DIR/crowddj" "$app_dir/Contents/MacOS/CrowdDJ"
    chmod +x "$app_dir/Contents/MacOS/CrowdDJ"

    # Convert assets/icon.png into icon.icns if sips + iconutil are available on macOS
    if [ -f "$ROOT_DIR/assets/icon.png" ] && command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
        local iconset="$ROOT_DIR/build/CrowdDJ.iconset"
        rm -rf "$iconset"
        mkdir -p "$iconset"
        sips -z 16 16     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_16x16.png" >/dev/null 2>&1 || true
        sips -z 32 32     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_16x16@2x.png" >/dev/null 2>&1 || true
        sips -z 32 32     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_32x32.png" >/dev/null 2>&1 || true
        sips -z 64 64     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_32x32@2x.png" >/dev/null 2>&1 || true
        sips -z 128 128   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_128x128.png" >/dev/null 2>&1 || true
        sips -z 256 256   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_128x128@2x.png" >/dev/null 2>&1 || true
        sips -z 256 256   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_256x256.png" >/dev/null 2>&1 || true
        sips -z 512 512   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_256x256@2x.png" >/dev/null 2>&1 || true
        iconutil -c icns "$iconset" -o "$app_dir/Contents/Resources/icon.icns" >/dev/null 2>&1 || true
        rm -rf "$iconset"
    elif [ -f "$ROOT_DIR/assets/icon.png" ]; then
        cp "$ROOT_DIR/assets/icon.png" "$app_dir/Contents/Resources/icon.png"
    fi

    cat > "$app_dir/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleName</key>
    <string>CrowdDJ</string>
    <key>CFBundleDisplayName</key>
    <string>CrowdDJ</string>
    <key>CFBundleIdentifier</key>
    <string>com.github.mrpoundsign.crowddj</string>
    <key>CFBundleVersion</key>
    <string>${VERSION}</string>
    <key>CFBundleShortVersionString</key>
    <string>${VERSION}</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleExecutable</key>
    <string>CrowdDJ</string>
    <key>CFBundleIconFile</key>
    <string>icon.icns</string>
    <key>NSHighResolutionCapable</key>
    <true/>
    <key>LSMinimumSystemVersion</key>
    <string>12.0</string>
</dict>
</plist>
EOF

    if command -v codesign >/dev/null 2>&1; then
        codesign --force --deep --sign - "$app_dir" 2>/dev/null || true
    fi

    [ -f "$ROOT_DIR/LICENSE" ] && cp "$ROOT_DIR/LICENSE" "$staging/"
    [ -f "$ROOT_DIR/FyneApp.toml" ] && cp "$ROOT_DIR/FyneApp.toml" "$staging/"
    (cd "$staging" && tar -czf "$tar_file" .)
    rm -rf "$staging"
    echo "✓ Successfully packaged $tar_file"
}

package_all() {
    build_installer

    echo "==> Packaging portable zip distribution..."
    mkdir -p "$DIST_DIR"
    local zip_name="CrowdDJ-v${VERSION}-windows-amd64.zip"
    rm -f "$DIST_DIR/$zip_name"
    if command -v zip >/dev/null 2>&1; then
        (cd "$ROOT_DIR" && zip -j "$DIST_DIR/$zip_name" "crowddj.exe" LICENSE FyneApp.toml)
    elif command -v python3 >/dev/null 2>&1; then
        (cd "$ROOT_DIR" && python3 -c "import zipfile, os; z = zipfile.ZipFile('$DIST_DIR/$zip_name', 'w', zipfile.ZIP_DEFLATED); [z.write(f, arcname=f) for f in ['crowddj.exe', 'LICENSE', 'FyneApp.toml'] if os.path.exists(f)]; z.close()")
    elif command -v powershell.exe >/dev/null 2>&1; then
        powershell.exe -NoProfile -Command "Compress-Archive -Path 'crowddj.exe', 'LICENSE', 'FyneApp.toml' -DestinationPath '$DIST_DIR/$zip_name' -Force"
    fi

    echo "==> Consolidating release checksums..."
    (cd "$DIST_DIR" && rm -f checksums.txt SHA256SUMS.txt && sha256sum * >> checksums.txt && sort -k2 -o checksums.txt checksums.txt && cp -f checksums.txt SHA256SUMS.txt)
    echo "✓ Release artifacts packaged in $DIST_DIR:"
    ls -la "$DIST_DIR"
}

case "$TARGET" in
    win)
        build_win
        ;;
    installer)
        build_installer
        ;;
    mac)
        build_mac
        ;;
    package-mac)
        package_mac
        ;;
    package|all)
        package_all
        ;;
    test)
        run_test
        ;;
    clean)
        echo "==> Cleaning build artifacts..."
        rm -f "$BIN_OUTPUT" "$ROOT_DIR/crowddj" "$ROOT_DIR/CrowdDJ-Setup.exe"
        rm -rf "$DIST_DIR" "$ROOT_DIR/build"
        echo "✓ Clean complete."
        ;;
    *)
        echo "Unknown target: $TARGET (use: win, installer, mac, package-mac, package, all, test, clean)"
        exit 1
        ;;
esac
