#!/bin/sh
# Builds "WiFi Transfer.app" (universal: Apple Silicon + Intel) and dist/WiFiTransfer-<version>.dmg
# Needs: macOS with Xcode command line tools, Go 1.22+.
#
# Signing: set SIGN_ID to a "Developer ID Application" identity to sign for
# distribution (and NOTARY_PROFILE to a notarytool keychain profile to notarize).
# Without it the app is ad-hoc signed: fine on this Mac; on other Macs the first
# launch must be allowed in System Settings > Privacy & Security > Open Anyway.
set -e
cd "$(dirname "$0")"

VERSION=$(sed -n 's/.*appVersion *= *"\(.*\)"/\1/p' main.go)
APP="dist/mac/WiFi Transfer.app"
DMG="dist/WiFiTransfer-$VERSION.dmg"
export MACOSX_DEPLOYMENT_TARGET=13.0

echo "Building WiFi Transfer $VERSION for macOS"
go run ./tools/mkicon
iconutil -c icns assets/AppIcon.iconset -o assets/AppIcon.icns

rm -rf dist/mac && mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
for arch in arm64 amd64; do
  CGO_ENABLED=1 GOOS=darwin GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "dist/mac/wt-$arch" .
done
lipo -create -output "$APP/Contents/MacOS/WiFiTransfer" dist/mac/wt-arm64 dist/mac/wt-amd64
rm dist/mac/wt-arm64 dist/mac/wt-amd64
cp assets/AppIcon.icns "$APP/Contents/Resources/AppIcon.icns"

cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>WiFi Transfer</string>
  <key>CFBundleDisplayName</key><string>WiFi Transfer</string>
  <key>CFBundleIdentifier</key><string>com.wifitransfer.mac</string>
  <key>CFBundleExecutable</key><string>WiFiTransfer</string>
  <key>CFBundleIconFile</key><string>AppIcon</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$VERSION</string>
  <key>CFBundleVersion</key><string>$VERSION</string>
  <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.utilities</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSSupportsAutomaticGraphicsSwitching</key><true/>
  <key>NSHumanReadableCopyright</key><string>Send files between this Mac, phones and TVs over Wi-Fi.</string>
  <key>NSLocalNetworkUsageDescription</key><string>WiFi Transfer uses your local network so phones, TVs and other computers running WiFi Transfer can find this Mac and send and receive files.</string>
  <key>NSBonjourServices</key><array><string>_wifitransfer._tcp</string></array>
  <key>NSDownloadsFolderUsageDescription</key><string>WiFi Transfer saves received files in Downloads/WiFi Transfer.</string>
  <key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict>
</plist>
PLIST
plutil -lint "$APP/Contents/Info.plist" >/dev/null

if [ -n "$SIGN_ID" ]; then
  codesign --force --options runtime --timestamp -s "$SIGN_ID" "$APP"
else
  codesign --force -s - "$APP"
fi
codesign --verify --strict "$APP"

# Disk image: the app plus an Applications shortcut to drag it onto.
STAGE=dist/mac/dmg
mkdir -p "$STAGE"
cp -R "$APP" "$STAGE/"
ln -s /Applications "$STAGE/Applications"
rm -f "$DMG"
hdiutil create -quiet -volname "WiFi Transfer" -srcfolder "$STAGE" -fs HFS+ -format UDZO -imagekey zlib-level=9 -ov "$DMG"
rm -rf "$STAGE"
if [ -n "$SIGN_ID" ]; then codesign --force --timestamp -s "$SIGN_ID" "$DMG"; fi
if [ -n "$NOTARY_PROFILE" ]; then
  xcrun notarytool submit "$DMG" --keychain-profile "$NOTARY_PROFILE" --wait
  xcrun stapler staple "$DMG"
fi

lipo -archs "$APP/Contents/MacOS/WiFiTransfer"
ls -lh "$DMG"
