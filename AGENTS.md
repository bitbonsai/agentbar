# AgentBar notes for agents

## Releasing

Notarization happens on the Mac mini (`ssh macmini`). The laptop can sign, but
it has no notary login, so `scripts/release.sh --notarize` fails there.

The notary login is the keychain profile **`mwolff-notary`** on the Mac mini.
`slirc-notary` there is an older login that also works; other projects use it,
so leave it in place.

1. Bump `CFBundleShortVersionString` and `CFBundleVersion` in
   `macos/Info.plist`, and the version and update notes in `docs/index.html`.
   Commit, but do not push yet: `docs/` is the live site.
2. `./scripts/release.sh` tests, builds and signs on the laptop. It also
   rewrites `docs/appcast.xml` for the un-notarized zip, so discard that:
   `git checkout -- docs/appcast.xml`.
3. `./scripts/notarize-macmini.sh` in a real terminal (in Rex:
   `rex split --keep-open -- ./scripts/notarize-macmini.sh`). The user types the
   Mac mini keychain password there; never ask for it in chat. Unlocking and
   notarizing must share one SSH session. The stapled zip and dmg land in `dist/`.
4. Check them: `xcrun stapler validate` on the dmg, and `spctl -a -vv -t exec`
   on the app unzipped from the zip (expect `source=Notarized Developer ID`).
5. Push `main`, then `gh release create v<version>` with the dmg and zip.
6. Notarizing changes the zip, so sign it again for Sparkle with
   `macos/.build/artifacts/sparkle/Sparkle/bin/sign_update --account agentbar <zip>`.
   Put the new signature, length, version and build in `docs/appcast.xml`, then
   commit and push it last, once the release download works.
