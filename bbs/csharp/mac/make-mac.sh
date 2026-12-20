#!/bin/sh
# Build ModemBBS for Apple Silicon Macs on any machine with the .NET 10 SDK.
# Output: mac/out/ModemBBS-mac-arm64.tar.gz (one executable, ModemBBS)
# On the Mac: tar xzf ModemBBS-mac-arm64.tar.gz && codesign -s - -f ModemBBS
set -e
cd "$(dirname "$0")"
dotnet publish ModemBBS.Mac.csproj -c Release -o out/bin
# tar keeps the executable bit, which a zip made on Windows would lose
tar -C out/bin -czf out/ModemBBS-mac-arm64.tar.gz --mode=755 --owner=0 --group=0 ModemBBS
echo "mac/out/ModemBBS-mac-arm64.tar.gz"
