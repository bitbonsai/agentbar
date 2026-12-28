#!/usr/bin/env bash
# Notarize an already signed build on the Mac mini, which holds the notary login.
#
#   ./scripts/release.sh             build + sign here first
#   ./scripts/notarize-macmini.sh    then this, in a real terminal
#
# Prompts for the Mac mini's keychain password. Unlock and notarization share
# one SSH session on purpose: the unlock may not carry over to another one.
# Leaves the stapled zip and dmg in dist/. Publishes nothing.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST="${NOTARY_HOST:-macmini}"
# Tried in order; the first login found in the Mac mini keychain is used.
PROFILES="${NOTARY_PROFILE:-slirc-notary agentbar-notary myarc-notary}"
IDENTITY="${CODESIGN_IDENTITY:-Developer ID Application: Mauricio Da Cunha Wolff (HX4V85BM62)}"
VERSION="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$ROOT/macos/Info.plist")"
NAME="AgentBar-$VERSION-macOS"

REMOTE="$(ssh "$HOST" 'mktemp -d /tmp/agentbar-notarize.XXXXXX')"
LOCAL="$(mktemp -d)"
trap 'rm -rf "$LOCAL"' EXIT

cat > "$LOCAL/run.sh" <<'REMOTE_SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
NAME="$1"; VERSION="$2"; PROFILES="$3"; IDENTITY="$4"

submit() {
  xcrun notarytool submit "$1" --keychain-profile "$PROFILE" --wait | tee submit.log
  grep -q 'status: Accepted' submit.log
}

echo "==> Unlock the login keychain on $(hostname)"
security unlock-keychain ~/Library/Keychains/login.keychain-db

PROFILE=""
for p in $PROFILES; do
  if xcrun notarytool history --keychain-profile "$p" >/dev/null 2>&1; then
    PROFILE="$p"
    break
  fi
done
if [ -z "$PROFILE" ]; then
  echo "no working notary login among: $PROFILES" >&2
  exit 1
fi
echo "==> Using notary login $PROFILE"

echo "==> Notarize the app"
submit "$NAME.zip"
mkdir stage
ditto -x -k "$NAME.zip" stage
xcrun stapler staple stage/AgentBar.app
rm "$NAME.zip"
ditto -c -k --keepParent stage/AgentBar.app "$NAME.zip"

echo "==> Build and notarize the dmg"
ln -s /Applications stage/Applications
hdiutil create -volname "AgentBar $VERSION" -srcfolder stage -ov -format UDZO "$NAME.dmg"
codesign --force --timestamp --sign "$IDENTITY" "$NAME.dmg"
submit "$NAME.dmg"
xcrun stapler staple "$NAME.dmg"
REMOTE_SCRIPT

echo "==> Copy $NAME.zip to $HOST:$REMOTE"
scp -q "$ROOT/dist/$NAME.zip" "$LOCAL/run.sh" "$HOST:$REMOTE/"
ssh -t "$HOST" "$(printf '%q ' bash "$REMOTE/run.sh" "$NAME" "$VERSION" "$PROFILES" "$IDENTITY")"

echo "==> Copy the notarized files back"
scp -q "$HOST:$REMOTE/$NAME.zip" "$HOST:$REMOTE/$NAME.dmg" "$LOCAL/"
xcrun stapler validate "$LOCAL/$NAME.dmg"
mv "$LOCAL/$NAME.zip" "$LOCAL/$NAME.dmg" "$ROOT/dist/"
echo "==> Done: $NAME is notarized. Nothing is published yet."
