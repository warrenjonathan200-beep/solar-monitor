#!/bin/sh
# Builds both Windows programs into ./dist. Needs Go 1.24 or newer.
# The program icon is added if windres (mingw-w64) is installed.
set -e
cd "$(dirname "$0")"
mkdir -p dist
export GOOS=windows GOARCH=amd64
for p in "server SolarMonitor" "corner-panel SolarCorner"; do
  set -- $p
  (
    cd "$1"
    if command -v x86_64-w64-mingw32-windres >/dev/null; then
      x86_64-w64-mingw32-windres --preprocessor=cat app.rc -O coff -o rsrc_windows_amd64.syso
    fi
    go build -trimpath -ldflags "-s -w -H windowsgui" -o "../dist/$2.exe" .
  )
done
ls -l dist
