#!/bin/sh
# Build ModemMusic.app for Apple Silicon Macs, on any machine with the .NET 10 SDK
# (Windows Git Bash, Linux or macOS). Output: gui/out/ModemMusic-mac-arm64.tar.gz
# On the Mac: tar xzf ModemMusic-mac-arm64.tar.gz && codesign --force --deep -s - ModemMusic.app
set -e
cd "$(dirname "$0")"
dotnet publish ModemMusic.Gui.csproj -c Release -r osx-arm64 -o out/mac
rm -rf out/ModemMusic.app
mkdir -p out/ModemMusic.app/Contents/MacOS
cp out/mac/ModemMusic out/ModemMusic.app/Contents/MacOS/
cat > out/ModemMusic.app/Contents/Info.plist <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>ModemMusic</string>
  <key>CFBundleDisplayName</key><string>ModemMusic</string>
  <key>CFBundleExecutable</key><string>ModemMusic</string>
  <key>CFBundleIdentifier</key><string>local.modemmusic</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>1.0</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>LSMinimumSystemVersion</key><string>12.0</string>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
EOF
# tar keeps the executable bit, which a zip made on Windows would lose
tar -C out -czf out/ModemMusic-mac-arm64.tar.gz --mode=755 --owner=0 --group=0 ModemMusic.app
echo "out/ModemMusic-mac-arm64.tar.gz"
