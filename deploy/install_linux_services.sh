#!/usr/bin/env bash
set -euo pipefail

INSTALL_DIR="/opt/keeplink"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

sudo mkdir -p "$INSTALL_DIR"
sudo cp "$ROOT_DIR/dist/keeplink-gateway-linux" "$INSTALL_DIR/"
sudo cp "$ROOT_DIR/dist/keeplink-relay-linux" "$INSTALL_DIR/"
sudo chmod +x "$INSTALL_DIR/keeplink-gateway-linux" "$INSTALL_DIR/keeplink-relay-linux"

if [[ ! -f "$INSTALL_DIR/gateway.json" ]]; then
  sudo cp "$ROOT_DIR/configs/gateway.json" "$INSTALL_DIR/gateway.json"
fi
if [[ ! -f "$INSTALL_DIR/relay-blue.json" ]]; then
  sudo cp "$ROOT_DIR/configs/relay.json" "$INSTALL_DIR/relay-blue.json"
fi

sudo cp "$SCRIPT_DIR/keeplink-gateway.service" /etc/systemd/system/keeplink-gateway.service
sudo cp "$SCRIPT_DIR/keeplink-relay@.service" /etc/systemd/system/keeplink-relay@.service

sudo systemctl daemon-reload
sudo systemctl enable --now keeplink-gateway
sudo systemctl enable --now keeplink-relay@blue

echo "Installed and started keeplink-gateway and keeplink-relay@blue."
echo "To add another relay slot (e.g. green), create $INSTALL_DIR/relay-green.json and run:"
echo "  sudo systemctl enable --now keeplink-relay@green"
