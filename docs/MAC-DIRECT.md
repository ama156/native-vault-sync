# Direct Sync on Windows, Mac, and iPhone

Direct Sync uses the same Vault Sync Bridge settings on Windows, macOS, and iPhone with Obsidian 1.15.1. Enter the server address, sign in to the custom account, select an existing encrypted remote vault, and supply its encryption password. Use the Bridge settings to refresh your vault list, change attachment preferences, or open native Sync activity.

Direct mode sends HTTPS account requests to the configured origin and opens a direct WebSocket to that server. The desktop request helper rejects HTTP redirects. The iPhone uses Obsidian's mobile HTTP helper. All three share the session, vault picker, settings, and WebSocket bootstrap. Per-build fingerprints guard the native account binding. Each platform stores its own connection preferences, and credentials stay in device-local encrypted storage.

| | Desktop routing | Direct Sync |
| --- | --- | --- |
| Availability | Existing routed setups and other supported desktop builds | Windows, Mac, and iPhone on Obsidian 1.15.1. Default on fresh desktop setups. |
| Login and vault selection | Native Obsidian settings | Vault Sync Bridge settings |
| Network path | Electron account routing and embedded local relay | Direct HTTPS and WebSocket |
| Existing desktop connection | Can continue to use this mode | Start with an unused native account and an unconnected local vault |

The published [0.2.0 release](https://github.com/ama156/native-vault-sync/releases/tag/0.2.0) still contains the original Mac adapter. To build the development version from this repository, run `npm ci` and `npm run build:plugin`. Use the files from `plugin/dist/`.

## Install 0.2.6 with BRAT

Choose **Add beta plugin**, enter `ama156/native-vault-sync`, and select **0.2.6** on each device. Start in **Settings → Vault Sync Bridge**. For iPhone device prerequisites, see the [mobile guide](MOBILE-STATUS.md).

## Install the Mac-only 0.2.1 prerelease with BRAT

Version **0.2.1** is a historical Mac-only Direct Sync build. Build its standalone plugin assets using `node tools/build-mac-prerelease.cjs`.

## Try the local build

1. Use a disposable desktop profile with Obsidian **1.15.1**, a fresh native account state, and an unconnected test vault. Enable the native Sync core plugin. If needed, create an encrypted remote **test vault** in the server dashboard or using desktop routing in a separate profile.
2. Put `main.js` and `manifest.json` in the test vault's `.obsidian/plugins/vault-sync-bridge/` directory and enable **Vault Sync Bridge**.
3. In **Settings → Vault Sync Bridge**, open the Direct Sync settings.
4. Enter your HTTPS server origin and sign in in bridge settings. Select the remote test vault and use **Unlock and connect**. If the app previously saved an empty signed-out account record, use **Prepare empty account record** in the same disposable profile and restart.

Existing routed setups and explicit mode preferences keep their current adapter. To switch an existing Windows or Mac setup to Direct Sync, let the current vault finish syncing. While routing is active, disconnect the remote vault and sign out in Obsidian. Then disable **Custom server routing** in Bridge settings, choose **Use Direct Sync after restart**, and restart Obsidian. If the Bridge detects a saved empty signed-out account, use **Prepare empty account record** and restart again. Sign in and reconnect to the original remote vault from Bridge settings using its encryption password.

To switch back, disconnect the remote vault in Obsidian, choose **Sign out / disable** in Bridge settings, choose **Use desktop routing after restart**, and restart.

In Direct Sync, use **Settings → Vault Sync Bridge → Remote vaults → Refresh vault list**, including when the current local vault is already connected. Obsidian's native **Sync → Manage** dialog uses the native account API, which Direct Sync keeps separate from the custom account. The native dialog can fail to list vaults while the custom Sync connection is active.

## Development verification

`npm run test:plugin` covers platform selection, both mobile load paths, account guards, secret storage, and the original desktop relay. The `tools/mac-direct-proof.cjs` harness runs two copied Obsidian 1.15.1 apps with isolated profiles and a disposable 0.2.0 server. Supply absolute or relative paths through `SYNC_TEST_ELECTRON`, `OBSIDIAN_TEST_ASAR` (desktop 1.15.1), `SYNC_TEST_BOOTSTRAP_ASAR`, `SYNC_TEST_REFERENCE_ASAR` (desktop 1.8.7, for test vault crypto metadata), and `SYNC_TEST_BINARY`. Build the plugin first with `npm run build:plugin`. The harness uses synthetic data and a loopback connection.

The Mac sandbox run passed login, vault selection, encrypted note sync, reverse transfer of an attachment over 2 MiB, restart recovery, sign-out, and opening bridge settings in the Mac app. The test used copied app resources and two disposable Apple Silicon profiles.

A separate Windows smoke test used the verified desktop 1.15.1 bundle in a copied Windows runtime with a disposable profile and a loopback protocol fixture. It verified encrypted secret storage, sign-in, vault listing, and native Direct Sync connection setup.
