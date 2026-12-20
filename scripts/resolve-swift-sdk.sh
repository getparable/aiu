#!/bin/sh
# Resolve the macOS SDK for compiling AIU.app's SwiftUI frontend.
#
# Prints an explicit SDK path on stdout when a fallback SDK is needed (or when
# SWIFT_SDK is set), or nothing when swiftc's default SDK already works.
#
# Command Line Tools on macOS 27 defaults MacOSX.sdk to MacOSX27.x.sdk, where
# SwiftUI's @State is an external macro backed by SwiftUIMacros — a compiler
# plugin shipped with full Xcode 27 but omitted from Command Line Tools. When
# Command Line Tools also includes MacOSX26.sdk, AIU (which targets macOS 26.0)
# compiles cleanly against it without requiring a full Xcode installation.
set -eu

if [ -n "${SWIFT_SDK:-}" ]; then
  printf '%s\n' "$SWIFT_SDK"
  exit 0
fi

SWIFT_CMD="${SWIFT:-swiftc -O -parse-as-library -swift-version 5 -disable-sandbox}"
TARGET="$(uname -m)-apple-macosx26.0"

probe_sdk() {
  # shellcheck disable=SC2086
  if [ "$#" -gt 0 ]; then
    printf 'import SwiftUI\nstruct _P: View { @State var x = 0; var body: some View { EmptyView() } }\n' \
      | $SWIFT_CMD -sdk "$1" -target "$TARGET" -typecheck - 2>&1
  else
    printf 'import SwiftUI\nstruct _P: View { @State var x = 0; var body: some View { EmptyView() } }\n' \
      | $SWIFT_CMD -target "$TARGET" -typecheck - 2>&1
  fi
}

if probe_err=$(probe_sdk); then
  exit 0
fi

case "$probe_err" in
  *SwiftUIMacros*) ;;
  *)
    # Unrelated compiler error; let the main swiftc invocation report it directly.
    exit 0
    ;;
esac

try_sdk_dir() {
  dir="$1"
  [ -d "$dir" ] || return 1
  for cand in "$dir/MacOSX26.sdk" "$dir"/MacOSX26.*.sdk; do
    [ -d "$cand" ] || continue
    if probe_sdk "$cand" >/dev/null; then
      echo "note: default SDK requires SwiftUIMacros (missing in Command Line Tools); using $cand" >&2
      printf '%s\n' "$cand"
      return 0
    fi
  done
  return 1
}

default_sdk=$(xcrun --show-sdk-path 2>/dev/null || true)
default_dir=""
if [ -n "$default_sdk" ]; then
  default_dir=$(dirname "$default_sdk")
  if try_sdk_dir "$default_dir"; then
    exit 0
  fi
fi

clt_dir="/Library/Developer/CommandLineTools/SDKs"
if [ "$default_dir" != "$clt_dir" ] && try_sdk_dir "$clt_dir"; then
  exit 0
fi

cat >&2 <<'EOF'
error: SwiftUI @State requires the SwiftUIMacros plugin, which is not included in
       Command Line Tools, and no compatible MacOSX26 SDK was found.
       Install Xcode 27 and select it with:
         sudo xcode-select -s /Applications/Xcode.app/Contents/Developer
       or pass SWIFT_SDK=/path/to/MacOSX26.sdk.
EOF
exit 1
