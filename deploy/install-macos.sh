#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALL_BIN="${INSTALL_BIN:-$HOME/.local/bin/signal-relay}"
DATA_DIR="$HOME/Library/Application Support/signal-relay"
CONFIG_PATH="$DATA_DIR/config.yaml"
LOG_DIR="$HOME/Library/Logs/signal-relay"
PLIST_DIR="$HOME/Library/LaunchAgents"
PLIST_PATH="$PLIST_DIR/com.signalrelay.server.plist"

echo "==> Checking prerequisites..."
for cmd in go node npm signal-cli; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: '$cmd' is not installed or not in PATH."
    echo "Install via Homebrew: brew install go node signal-cli"
    exit 1
  fi
done

echo "==> Building SignalRelay single binary (with embedded PWA)..."
make -C "$REPO_ROOT" build

echo "==> Installing binary to $INSTALL_BIN..."
mkdir -p "$(dirname "$INSTALL_BIN")"
cp "$REPO_ROOT/bin/signal-relay" "$INSTALL_BIN"
chmod 755 "$INSTALL_BIN"

if [ ! -f "$CONFIG_PATH" ]; then
  echo "==> Running initial configuration (set your admin password)..."
  "$INSTALL_BIN" init --config "$CONFIG_PATH"
else
  echo "==> Existing config found at $CONFIG_PATH (skipping init)."
fi

echo "==> Installing macOS LaunchAgent..."
mkdir -p "$LOG_DIR" "$PLIST_DIR"
sed \
  -e "s|{{BINARY_PATH}}|$INSTALL_BIN|g" \
  -e "s|{{CONFIG_PATH}}|$CONFIG_PATH|g" \
  -e "s|{{LOG_DIR}}|$LOG_DIR|g" \
  "$REPO_ROOT/deploy/com.signalrelay.server.plist.template" > "$PLIST_PATH"

launchctl bootout "gui/$(id -u)" "$PLIST_PATH" 2>/dev/null || true
launchctl bootstrap "gui/$(id -u)" "$PLIST_PATH"

echo ""
echo "SignalRelay is installed and running on http://127.0.0.1:8443!"
echo "Logs: $LOG_DIR/signal-relay.stderr.log"
echo ""
echo "Expose over HTTPS using either:"
echo "  - Tailscale Serve (easiest, private to your tailnet):"
echo "      tailscale serve --bg http://127.0.0.1:8443"
echo "  - Cloudflare Tunnel (custom domain):"
echo "      See deploy/cloudflared-config.example.yml"
echo ""
echo "Optional: import existing macOS Signal Desktop history:"
echo "  brew install sqlcipher"
echo "  $INSTALL_BIN import-desktop --dry-run"
echo "  $INSTALL_BIN import-desktop"
