#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LOCAL_BIN_DIR="${LOCAL_BIN_DIR:-$HOME/.local/bin}"
INSTALL_BIN="$LOCAL_BIN_DIR/signal-relay"
CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/signal-relay"
CONFIG_PATH="$CONFIG_DIR/config.yaml"
UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
UNIT_PATH="$UNIT_DIR/signal-relay.service"

echo "==> Checking prerequisites..."
for cmd in go node npm signal-cli; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "Error: '$cmd' is not installed or not in PATH."
    exit 1
  fi
done

echo "==> Building SignalRelay single binary (with embedded PWA)..."
if [ ! -d "$REPO_ROOT/web/node_modules" ]; then
  (cd "$REPO_ROOT/web" && npm install)
fi
make -C "$REPO_ROOT" build

echo "==> Installing binary to $INSTALL_BIN..."
mkdir -p "$LOCAL_BIN_DIR"
cp "$REPO_ROOT/bin/signal-relay" "$INSTALL_BIN"
chmod 755 "$INSTALL_BIN"

if [ ! -f "$CONFIG_PATH" ]; then
  echo "==> Running initial configuration (set your admin password)..."
  "$INSTALL_BIN" init --config "$CONFIG_PATH"
else
  echo "==> Existing config found at $CONFIG_PATH (skipping init)."
fi

echo "==> Installing systemd user service..."
mkdir -p "$UNIT_DIR"
sed \
  -e "s|{{BINARY_PATH}}|$INSTALL_BIN|g" \
  -e "s|{{CONFIG_PATH}}|$CONFIG_PATH|g" \
  -e "s|{{LOCAL_BIN_DIR}}|$LOCAL_BIN_DIR|g" \
  "$REPO_ROOT/deploy/signal-relay.service.template" > "$UNIT_PATH"

systemctl --user daemon-reload
systemctl --user enable --now signal-relay.service

echo ""
echo "SignalRelay is installed and running on http://127.0.0.1:8443!"
echo "Logs: journalctl --user -u signal-relay -f"
echo "Tip: To keep SignalRelay running when logged out, run: sudo loginctl enable-linger $USER"
echo ""
echo "Expose over HTTPS using either:"
echo "  - Tailscale Serve: tailscale serve --bg http://127.0.0.1:8443"
echo "  - Cloudflare Tunnel: see deploy/cloudflared-config.example.yml"
