# SignalRelay

**SignalRelay** is a self-hosted, BlueBubbles-style Signal messaging bridge and Progressive Web App (PWA) for **macOS, Linux, and Windows**.

It runs as a single zero-CGO Go binary on an always-on host alongside Signal Desktop, connects to a local `signal-cli` JSON-RPC daemon registered as a linked device, persists full chat/media state in a local pure-Go SQLite database, and serves an installable React + TypeScript PWA with real-time WebSocket sync and VAPID Web Push notifications.

## Screenshots

### Desktop PWA (Dark & Light Mode)

<table>
  <tr>
    <td align="center"><img src="docs/screenshots/desktop-dark.png" alt="SignalRelay Desktop PWA — Dark Mode" width="420" /><br /><sub>Desktop PWA — Dark Mode</sub></td>
    <td align="center"><img src="docs/screenshots/desktop-light.png" alt="SignalRelay Desktop PWA — Light Mode" width="420" /><br /><sub>Desktop PWA — Light Mode</sub></td>
  </tr>
</table>

### iOS Home Screen PWA

<table>
  <tr>
    <td align="center"><img src="docs/screenshots/ios-chats.png" alt="SignalRelay iOS PWA — Conversations" width="260" /><br /><sub>iOS PWA — Conversations (Light Mode)</sub></td>
    <td align="center"><img src="docs/screenshots/ios-thread.png" alt="SignalRelay iOS PWA — Group Thread" width="260" /><br /><sub>iOS PWA — Group Thread (Dark Mode)</sub></td>
  </tr>
</table>

## Features

- **Single Cross-Platform Binary**: Zero-CGO Go server (`CGO_ENABLED=0`) for macOS, Linux, and Windows embedding the compiled Vite React PWA and pure-Go SQLite (`modernc.org/sqlite`, WAL mode).
- **Coexists with Signal Desktop**: Uses 1 of Signal's 5 linked-device slots via `signal-cli` JSON-RPC daemon (Unix socket on macOS/Linux, TCP loopback `127.0.0.1:7583` on Windows); messages, read states, reactions, and deletes stay synchronized across your phone, Signal Desktop, and the PWA.
- **In-Browser QR Linking**: Built-in Setup Wizard links `signal-cli` via QR code directly from the web UI (`startLink` / `finishLink`).
- **Full Messaging UX**: 1:1 chats, group chats, Note to Self, contact & group avatars, Light/Dark/System themes, `@`-mention autocomplete, oEmbed/OpenGraph link preview completion & expansion, inline reply quotes, emoji reactions, delivery & read receipts, typing indicators, remote delete, image/video lightbox, voice note recording (`MediaRecorder`), file uploads with HTTP Range streaming (`206 Partial Content`).
- **PWA + Encrypted Web Push**: Custom Workbox Service Worker with IndexedDB offline cache, RFC 8291 VAPID Web Push notifications, and an optional *"Hide message preview in notifications"* privacy mode.
- **Optional Signal Desktop History Importer**: `signal-relay import-desktop` unwraps Signal Desktop's SQLCipher database (via macOS Keychain, Linux `secret-tool`/Keyring, Windows DPAPI, or `--sqlcipher-key`) in read-only temp copies and idempotently imports existing conversations, messages, reactions, avatars, and encrypted attachments.
- **Security First**: Binds to `127.0.0.1:8443` by default, Argon2id password hashing, per-IP login rate limiting, `HttpOnly; Secure; SameSite=Strict` session cookies, strict `Origin` checks, and revocable per-device sessions.

## Prerequisites

- **macOS**: `brew install go node signal-cli` (optional for history import: `brew install sqlcipher`)
- **Linux**: Install Go, Node.js, and [`signal-cli`](https://github.com/AsamK/signal-cli/releases) in `PATH` (optional for history import: `sqlcipher` + `libsecret-tools`)
- **Windows**: Install Go, Node.js, and [`signal-cli`](https://github.com/AsamK/signal-cli/releases) in `PATH` (optional for history import: `sqlcipher` in `PATH`)

## Quick Start

### 1. Build & Initialize

```bash
cd web && npm install && cd ..
make build
./bin/signal-relay init
```

`signal-relay init` prompts for an admin password (stored as an Argon2id hash) and writes `config.yaml` to your platform's config directory:
- **macOS**: `~/Library/Application Support/signal-relay/config.yaml`
- **Linux**: `~/.config/signal-relay/config.yaml`
- **Windows**: `%APPDATA%\signal-relay\config.yaml`

### 2. Run as a Background Service

- **macOS (`launchd` LaunchAgent)**:
  ```bash
  ./deploy/install-macos.sh
  ```
- **Linux (`systemd` user service)**:
  ```bash
  ./deploy/install-linux.sh
  ```
- **Windows (PowerShell Scheduled Task)**:
  ```powershell
  .\deploy\install-windows.ps1
  ```

Or run manually on any OS: `./bin/signal-relay serve` (cross-compile all platforms with `make build-all`).

### 3. Expose Over HTTPS

Browsers require HTTPS for Service Workers, Web Push notifications, and microphone access (voice notes). Never expose SignalRelay over plain HTTP on the public internet.

- **Option A — Tailscale Serve (recommended for private access):**
  ```bash
  tailscale serve --bg http://127.0.0.1:8443
  ```
- **Option B — Cloudflare Tunnel (custom domain):**
  See [deploy/cloudflared-config.example.yml](deploy/cloudflared-config.example.yml) for a ready-to-use `cloudflared` ingress template.

### 4. Link Your Signal Account

Open your HTTPS SignalRelay URL on any remote device, sign in with your admin password, and scan the QR code in the Setup Wizard from **Signal Mobile → Settings → Linked Devices → Link New Device**.

### 5. Optional: Import Signal Desktop History

```bash
# Preview counts without modifying SignalRelay's database
./bin/signal-relay import-desktop --dry-run

# Perform idempotent import (safe to re-run)
./bin/signal-relay import-desktop
```

macOS will prompt once to allow reading `"Signal Safe Storage"` from Keychain. The importer copies Signal Desktop's SQLite files to a temporary directory before reading so the live Signal Desktop app is never locked or modified.

## Development & Testing

```bash
# Run all Go (-race) and frontend (tsc + Vitest) tests
make test

# Local dev (HTTP localhost cookie mode)
go run ./cmd/signal-relay serve --dev-insecure-cookie --debug
# In another terminal:
cd web && npm run dev
```

## License

Licensed under the [MIT License](LICENSE).

