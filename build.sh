#!/usr/bin/env bash
set -euo pipefail

rm -rf dist
mkdir -p dist/client dist/gateway dist/relay

echo "Building Client (dist/client/)..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-s -w -H windowsgui" -o dist/client/keeplink-client.exe ./cmd/client
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o dist/client/keeplink-client-cli.exe ./cmd/client
cp configs/client.json dist/client/client.json
cp deploy/install_client_autostart.ps1 dist/client/

echo "Building Gateway (dist/gateway/)..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o dist/gateway/keeplink-gateway.exe ./cmd/gateway
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o dist/gateway/keeplink-gateway-linux ./cmd/gateway
cp configs/gateway.json dist/gateway/gateway.json
cp deploy/install_windows_services.ps1 dist/gateway/
cp deploy/keeplink-gateway.service dist/gateway/
cp deploy/install_linux_services.sh dist/gateway/

echo "Building Relay (dist/relay/)..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o dist/relay/keeplink-relay.exe ./cmd/relay
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o dist/relay/keeplink-relay-linux ./cmd/relay
cp configs/relay.json dist/relay/relay.json
cp deploy/add_windows_relay.ps1 dist/relay/
cp deploy/remove_windows_relay.ps1 dist/relay/
cp deploy/install_windows_services.ps1 dist/relay/
cp deploy/keeplink-relay@.service dist/relay/
cp deploy/install_linux_services.sh dist/relay/

echo "=== Distribution Packages ==="
ls -lh dist/client/ dist/gateway/ dist/relay/
