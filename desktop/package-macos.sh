#!/bin/sh
set -eu
cd "$(dirname "$0")"
app="bin/Grapevine.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp icons/grpvn.icns "$app/Contents/Resources/grpvn.icns"
MACOSX_DEPLOYMENT_TARGET=13.0 go build -trimpath -tags production -ldflags '-s -w' -o "$app/Contents/MacOS/grpvn" .
cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleName</key><string>Grapevine</string>
<key>CFBundleDisplayName</key><string>Grapevine</string>
<key>CFBundleIdentifier</key><string>com.offbyte.grpvn</string>
<key>CFBundleExecutable</key><string>grpvn</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleIconFile</key><string>grpvn.icns</string>
<key>CFBundleShortVersionString</key><string>0.15.11</string>
<key>CFBundleVersion</key><string>34</string>
<key>LSMinimumSystemVersion</key><string>13.0</string>
<key>NSHighResolutionCapable</key><true/>
<key>NSSupportsAutomaticGraphicsSwitching</key><true/>
<key>NSHumanReadableCopyright</key><string>Grapevine contributors</string>
</dict></plist>
PLIST
codesign --force --deep --sign - "$app"
ditto -c -k --sequesterRsrc --keepParent "$app" bin/grpvn-desktop-macos.zip
echo "Created desktop/bin/Grapevine.app and desktop/bin/grpvn-desktop-macos.zip"
