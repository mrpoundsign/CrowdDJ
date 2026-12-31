#!/usr/bin/env bash
set -euo pipefail

# CrowdDJ Build Script (WSL / Linux / macOS)
# Builds the Blood desktop/plugin application (blood/cdj-desktop) for Windows,
# Linux, and macOS, plus the slim Go Windows setup installer (cmd/installer).
#
# Usage:
#   ./build.sh win           # Build/stage Blood Windows GUI -> ./build/bin/crowddj.exe & CrowdDJ.exe
#   ./build.sh installer     # Pack Blood CrowdDJ.exe into Go CrowdDJ-Setup.exe & dist/
#   ./build.sh linux         # Build native Blood Linux GUI -> ./build/bin/crowddj
#   ./build.sh package-linux # Package Linux archive into dist/
#   ./build.sh mac           # Build native Blood macOS GUI -> ./build/bin/crowddj
#   ./build.sh package-mac   # Package macOS .app archive into dist/
#   ./build.sh package       # Build Windows installer + portable zip + checksums into dist/
#   ./build.sh test          # Run Go installer tests (-race) + Blood check & tests
#   ./build.sh screenshots   # Generate isolated headless documentation screenshots -> docs/screenshots/
#   ./build.sh lint          # Run Go installer lint + Blood lint
#   ./build.sh clean         # Clean build & dist outputs

TARGET="${1:-win}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BLOOD_DIR="$ROOT_DIR/blood"
BUILD_DIR="$ROOT_DIR/build"
BIN_DIR="$BUILD_DIR/bin"
BIN_OUTPUT="$BIN_DIR/crowddj.exe"
WIN_CANON_BIN="$BIN_DIR/CrowdDJ.exe"
SETUP_OUTPUT="$BIN_DIR/CrowdDJ-Setup.exe"
LINUX_BIN="$BIN_DIR/crowddj"
MAC_BIN="$BIN_DIR/crowddj"
DIST_DIR="$ROOT_DIR/dist"
WIN_STAGE_WSL="/mnt/c/Users/mrpou/Documents/Projects/Builds/CrowdDJ/rewrite_crowddj_blood"

DEFAULT_VERSION="$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$ROOT_DIR/plugin.json" 2>/dev/null | head -n1 || true)"
if [ -z "$DEFAULT_VERSION" ] && [ -f "$ROOT_DIR/FyneApp.toml" ]; then
    DEFAULT_VERSION="$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "$ROOT_DIR/FyneApp.toml" | head -n1 || true)"
fi
VERSION="${VERSION:-${DEFAULT_VERSION:-0.0.1}}"
VERSION="${VERSION#v}"

# Ensure blood, asdf, brew, and local go tools are in PATH
for dir in "$HOME/.blood/bin" "/home/linuxbrew/.linuxbrew/bin" "/home/linuxbrew/.linuxbrew/sbin" "$HOME/.asdf/shims" "$HOME/.asdf/bin" "$HOME/go/bin" "/usr/local/go/bin"; do
    if [ -d "$dir" ] && [[ ":$PATH:" != *":$dir:"* ]]; then
        export PATH="$dir:$PATH"
    fi
done

mkdir -p "$BIN_DIR"

if command -v git &>/dev/null && [ -d "$ROOT_DIR/.git" ] && [ -d "$ROOT_DIR/.githooks" ]; then
    git -C "$ROOT_DIR" config core.hooksPath .githooks 2>/dev/null || true
fi

run_lint() {
    echo "==> Verifying Go installer code modernizations (go fix -diff)..."
    local diff_out
    diff_out="$(go fix -diff ./...)"
    if [ -n "$diff_out" ]; then
        echo "$diff_out"
        echo "Error: Unfixed code modernization diffs found. Run 'go fix ./...' to apply them."
        exit 1
    fi
    echo "✓ Code modernizations verified (0 diff)!"

    echo "==> Running go vet..."
    go vet ./...

    echo "==> Running golangci-lint-v2..."
    if ! command -v golangci-lint-v2 &>/dev/null; then
        echo "Error: golangci-lint-v2 not found in PATH."
        exit 1
    fi
    golangci-lint-v2 run ./...
    echo "✓ Go lint passed (0 issues)!"

    echo "==> Running Blood lint..."
    (cd "$BLOOD_DIR" && blood lint)
    echo "✓ Blood lint passed!"
}

run_test() {
    echo "==> Running Go installer unit tests (with race detector)..."
    CGO_ENABLED=1 go test -race -count=1 ./...
    echo "✓ Go installer tests passed!"

    echo "==> Running Blood check & tests..."
    (cd "$BLOOD_DIR" && blood check && blood test --timeout 60)
    echo "✓ Blood tests passed!"
}

run_screenshots() {
    echo "==> Building Blood cdj-desktop for headless screenshots..."
    mkdir -p "$ROOT_DIR/docs/screenshots" "$BIN_DIR"
    (cd "$BLOOD_DIR" && blood pkg fetch && blood build --release cdj-desktop -o "$LINUX_BIN")
    chmod +x "$LINUX_BIN"
    "$LINUX_BIN" --screenshot "$ROOT_DIR/docs/screenshots"
    echo "✓ Documentation screenshots generated in $ROOT_DIR/docs/screenshots"
}

generate_winres_syso() {
    local out_prefix="$1"
    local product_name="$2"
    local description="$3"
    local orig_filename="$4"
    local icon_path="$ROOT_DIR/assets/icon.png"
    if [ ! -f "$icon_path" ]; then
        return 0
    fi
    local ver="${VERSION:-0.1.0}"
    ver="${ver#v}"
    local file_ver="${ver%%-*}"
    go tool go-winres simply \
        --arch amd64 \
        --out "$out_prefix" \
        --icon "$icon_path" \
        --manifest gui \
        --product-name "$product_name" \
        --file-description "$description" \
        --product-version "$ver" \
        --file-version "$file_ver" \
        --original-filename "$orig_filename"
}

verify_standard_win_dlls() {
    local exe_path="$1"
    if ! command -v x86_64-w64-mingw32-objdump &>/dev/null; then
        return 0
    fi
    echo "==> Verifying $(basename "$exe_path") DLL Dependencies..."
    local dlls
    dlls="$(x86_64-w64-mingw32-objdump -p "$exe_path" | sed -n 's/^[[:space:]]*DLL Name:[[:space:]]*//p' || true)"
    echo "$dlls" | sed 's/^/  /'
    local bad=""
    while IFS= read -r dll; do
        [ -z "$dll" ] && continue
        local lower
        lower="$(echo "$dll" | tr '[:upper:]' '[:lower:]')"
        case "$lower" in
            kernel32.dll|user32.dll|gdi32.dll|shell32.dll|advapi32.dll|ole32.dll|oleaut32.dll|comdlg32.dll|comctl32.dll|winmm.dll|ws2_32.dll|crypt32.dll|bcrypt.dll|opengl32.dll|dwmapi.dll|shlwapi.dll|imm32.dll|winhttp.dll|userenv.dll|psapi.dll|version.dll|ntdll.dll|uxtheme.dll|cfgmgr32.dll|setupapi.dll|propsys.dll|shcore.dll|powrprof.dll|msvcrt.dll|ucrtbase.dll|vcruntime*.dll|msvcp*.dll|api-ms-win-*.dll|mf*.dll|d3d*.dll|dcomp.dll|dxgi.dll|d2d1.dll|dwrite.dll|netapi32.dll|iphlpapi.dll|secur32.dll|ncrypt.dll|rpcrt4.dll|dbghelp.dll|wininet.dll|credui.dll|wtsapi32.dll|msimg32.dll|glu32.dll)
                ;;
            *)
                bad="${bad} ${dll}"
                ;;
        esac
    done <<< "$dlls"
    if [ -n "$bad" ]; then
        echo "Error: non-standard DLL dependencies detected in $(basename "$exe_path"):$bad" >&2
        exit 1
    fi
}

build_win() {
    echo "==> Preparing Blood Windows GUI executable v${VERSION}..."
    mkdir -p "$BIN_DIR"
    if [ -n "${PREBUILT_WIN_BIN:-}" ] && [ -f "$PREBUILT_WIN_BIN" ]; then
        echo "==> Using prebuilt Windows binary: $PREBUILT_WIN_BIN"
        local src_abs dst_abs
        src_abs="$(readlink -f "$PREBUILT_WIN_BIN" 2>/dev/null || echo "$PREBUILT_WIN_BIN")"
        dst_abs="$(readlink -f "$WIN_CANON_BIN" 2>/dev/null || echo "$WIN_CANON_BIN")"
        if [ "$src_abs" != "$dst_abs" ]; then
            cp -f "$PREBUILT_WIN_BIN" "$WIN_CANON_BIN"
        fi
        cp -f "$PREBUILT_WIN_BIN" "$BIN_OUTPUT"
    else
        "$BLOOD_DIR/scripts/build-windows.sh"
        cp -f "$BIN_DIR/CrowdDJ-blood.exe" "$BIN_OUTPUT"
        cp -f "$BIN_DIR/CrowdDJ-blood.exe" "$WIN_CANON_BIN"
    fi

    if [ -f "$ROOT_DIR/plugin.json" ]; then
        cp -f "$ROOT_DIR/plugin.json" "$BIN_DIR/plugin.json"
    fi

    verify_standard_win_dlls "$BIN_OUTPUT"
    echo "✓ Ready: $BIN_OUTPUT (and $WIN_CANON_BIN)"
}

clean_installer_payload() {
    local payload_dir="$ROOT_DIR/cmd/installer/payload"
    mkdir -p "$payload_dir"
    find "$payload_dir" -mindepth 1 ! -name 'placeholder.txt' -exec rm -rf {} + 2>/dev/null || true
    touch "$payload_dir/placeholder.txt"
    rm -rf "$BUILD_DIR/installer_payload_stage_win"
    rm -f "$ROOT_DIR/cmd/installer/rsrc_windows_amd64.syso"
}

build_installer() {
    if ! command -v x86_64-w64-mingw32-gcc &>/dev/null; then
        echo "Error: x86_64-w64-mingw32-gcc cross-compiler not found in PATH."
        exit 1
    fi

    build_win

    local inst_payload_dir="$ROOT_DIR/cmd/installer/payload"
    local stage_dir="$BUILD_DIR/installer_payload_stage_win"
    clean_installer_payload
    trap 'clean_installer_payload' RETURN

    generate_winres_syso "$ROOT_DIR/cmd/installer/rsrc" "CrowdDJ Setup" "CrowdDJ Guided Setup Installer" "CrowdDJ-Setup.exe"

    echo "==> Packing compressed Blood Windows payload for setup installer..."
    mkdir -p "$DIST_DIR" "$stage_dir"
    cp -f "$BIN_OUTPUT" "$stage_dir/crowddj-core.exe"
    [ -f "$ROOT_DIR/plugin.json" ] && cp -f "$ROOT_DIR/plugin.json" "$stage_dir/plugin.json"
    [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$stage_dir/LICENSE"
    go run github.com/mrpoundsign/appinstaller/cmd/packpayload \
        -src "$stage_dir" \
        -out "$inst_payload_dir/payload.tar.zst"
    rm -rf "$stage_dir"

    echo "==> Building Fyne GUI installer CrowdDJ-Setup.exe v${VERSION}..."
    CC=x86_64-w64-mingw32-gcc \
    CGO_ENABLED=1 \
    GOOS=windows \
    GOARCH=amd64 \
        go build -trimpath \
        -ldflags="-H windowsgui -s -w -X main.AppVersion=${VERSION} -extldflags '-static-libgcc'" \
        -o "$SETUP_OUTPUT" \
        ./cmd/installer

    cp -f "$SETUP_OUTPUT" "$DIST_DIR/CrowdDJ-v${VERSION}-windows-amd64-setup.exe"
    verify_standard_win_dlls "$SETUP_OUTPUT"

    # Stage into Windows Builds folder when running on WSL
    if [ -d "/mnt/c/Users/mrpou/Documents/Projects/Builds" ]; then
        mkdir -p "$WIN_STAGE_WSL"
        cp -f "$SETUP_OUTPUT" "$WIN_STAGE_WSL/CrowdDJ-Setup.exe"
        echo "✓ Staged installer: $WIN_STAGE_WSL/CrowdDJ-Setup.exe"
    fi

    clean_installer_payload
    trap - RETURN

    echo "✓ Successfully built $SETUP_OUTPUT and $DIST_DIR/CrowdDJ-v${VERSION}-windows-amd64-setup.exe"
}

build_linux() {
    echo "==> Building Blood CrowdDJ v${VERSION} (Linux)..."
    mkdir -p "$BIN_DIR"
    (cd "$BLOOD_DIR" && blood pkg fetch && blood build --release cdj-desktop -o "$LINUX_BIN")
    chmod +x "$LINUX_BIN"
    echo "✓ Built $LINUX_BIN"
}

package_linux() {
    build_linux
    mkdir -p "$DIST_DIR"
    local tar_file="$DIST_DIR/CrowdDJ-v${VERSION}-linux-amd64.tar.gz"
    local stage="$BUILD_DIR/package_staging_linux"
    rm -rf "$stage" "$tar_file"
    mkdir -p "$stage"
    cp -f "$LINUX_BIN" "$stage/crowddj"
    [ -f "$ROOT_DIR/plugin.json" ] && cp -f "$ROOT_DIR/plugin.json" "$stage/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$stage/"
    [ -f "$ROOT_DIR/assets/icon.png" ] && cp -f "$ROOT_DIR/assets/icon.png" "$stage/icon.png"
    (cd "$stage" && tar -czf "$tar_file" .)
    rm -rf "$stage"
    echo "✓ Successfully packaged $tar_file"
}

build_mac() {
    local arch
    arch="$(uname -m)"
    local pkg_arch="arm64"
    if [ "$arch" = "x86_64" ]; then
        pkg_arch="amd64"
    fi

    echo "==> Building Blood CrowdDJ v${VERSION} (macOS ${pkg_arch})..."
    mkdir -p "$BIN_DIR"
    (cd "$BLOOD_DIR" && blood pkg fetch && blood build --release cdj-desktop -o "$MAC_BIN")
    chmod +x "$MAC_BIN"
    echo "✓ Built $MAC_BIN"
}

package_mac() {
    if [ ! -f "$MAC_BIN" ]; then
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

    local staging="$BUILD_DIR/package_staging_mac"
    local app_dir="$staging/CrowdDJ.app"
    rm -rf "$staging"
    mkdir -p "$app_dir/Contents/MacOS" "$app_dir/Contents/Resources"

    cp "$MAC_BIN" "$app_dir/Contents/MacOS/CrowdDJ"
    chmod +x "$app_dir/Contents/MacOS/CrowdDJ"

    if [ -f "$ROOT_DIR/assets/icon.png" ] && command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
        local iconset="$BUILD_DIR/CrowdDJ.iconset"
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

    [ -f "$ROOT_DIR/plugin.json" ] && cp "$ROOT_DIR/plugin.json" "$staging/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp "$ROOT_DIR/LICENSE" "$staging/"
    # Curated installers resolve the darwin binary beside plugin.json at the tar root.
    cp -f "$MAC_BIN" "$staging/crowddj"
    chmod +x "$staging/crowddj"
    (cd "$staging" && tar -czf "$tar_file" .)
    rm -rf "$staging"
    echo "✓ Successfully packaged $tar_file"
}

package_all() {
    build_installer

    echo "==> Packaging portable zip distribution..."
    mkdir -p "$DIST_DIR"
    local zip_name="CrowdDJ-v${VERSION}-windows-amd64.zip"
    local zip_stage="$BUILD_DIR/package_staging_win"
    rm -rf "$zip_stage" "$DIST_DIR/$zip_name"
    mkdir -p "$zip_stage"
    cp -f "$BIN_OUTPUT" "$zip_stage/CrowdDJ.exe"
    [ -f "$ROOT_DIR/plugin.json" ] && cp -f "$ROOT_DIR/plugin.json" "$zip_stage/plugin.json"
    [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$zip_stage/LICENSE"

    if command -v zip >/dev/null 2>&1; then
        (cd "$zip_stage" && zip -r "$DIST_DIR/$zip_name" .)
    elif command -v python3 >/dev/null 2>&1; then
        (cd "$zip_stage" && python3 -c "import zipfile, os; z = zipfile.ZipFile('$DIST_DIR/$zip_name', 'w', zipfile.ZIP_DEFLATED); [z.write(f, arcname=f) for f in sorted(os.listdir('.')) if os.path.isfile(f)]; z.close()")
    fi
    rm -rf "$zip_stage"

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
    linux)
        build_linux
        ;;
    package-linux)
        package_linux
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
    screenshots)
        run_screenshots
        ;;
    lint)
        run_lint
        ;;
    clean)
        echo "==> Cleaning build artifacts..."
        rm -f "$ROOT_DIR/crowddj" "$ROOT_DIR/crowddj.exe" "$ROOT_DIR/CrowdDJ-Setup.exe"
        rm -rf "$DIST_DIR" "$BUILD_DIR"
        echo "✓ Clean complete."
        ;;
    *)
        echo "Unknown target: $TARGET (use: win, installer, linux, package-linux, mac, package-mac, package, all, test, screenshots, lint, clean)"
        exit 1
        ;;
esac
