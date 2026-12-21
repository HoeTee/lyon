package gateway

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (s *PublicServer) downloadsDir() string {
	if v := strings.TrimSpace(os.Getenv("LYON_DOWNLOADS_DIR")); v != "" {
		return v
	}
	return "/app/downloads"
}

func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		host = "127.0.0.1:8080"
	}
	return scheme + "://" + host
}

func (s *PublicServer) handleInstallSh(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	apiKey := strings.TrimSpace(os.Getenv("LYON_INSTALL_API_KEY"))
	if apiKey == "" {
		apiKey = "lyon_user_dev_key"
	}
	script := fmt.Sprintf(`#!/usr/bin/env sh
set -eu

RUNTIME_URL="${LYON_RUNTIME_URL:-%s}"
API_KEY="${LYON_API_KEY:-%s}"
BIN_DIR="${LYON_BIN_DIR:-$HOME/.local/bin}"
CFG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/lyonex"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$OS" in
  linux) OS="linux" ;;
  darwin) OS="darwin" ;;
  *) echo "Unsupported OS: $OS" >&2; exit 1 ;;
esac
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "Unsupported arch: $ARCH" >&2; exit 1 ;;
esac
PLATFORM="${OS}-${ARCH}"

mkdir -p "$BIN_DIR" "$CFG_DIR"

echo "[lyon] Downloading lyon & ws-daemon (${PLATFORM}) from ${RUNTIME_URL}..."
curl -fsSL "${RUNTIME_URL}/downloads/${PLATFORM}/lyon" -o "${BIN_DIR}/lyon.tmp"
chmod +x "${BIN_DIR}/lyon.tmp"
mv -f "${BIN_DIR}/lyon.tmp" "${BIN_DIR}/lyon"
ln -sf "${BIN_DIR}/lyon" "${BIN_DIR}/lyonex"

if curl -fsSL "${RUNTIME_URL}/downloads/${PLATFORM}/ws-daemon" -o "${BIN_DIR}/ws-daemon.tmp" 2>/dev/null; then
  chmod +x "${BIN_DIR}/ws-daemon.tmp"
  mv -f "${BIN_DIR}/ws-daemon.tmp" "${BIN_DIR}/ws-daemon"
fi

cat > "${CFG_DIR}/config.json" <<EOF
{
  "runtime_url": "${RUNTIME_URL}",
  "user_api_key": "${API_KEY}",
  "ws_daemon_bin": "${BIN_DIR}/ws-daemon"
}
EOF
chmod 600 "${CFG_DIR}/config.json"

case ":${PATH}:" in
  *":${BIN_DIR}:"*) ;;
  *)
    for rc in "$HOME/.bashrc" "$HOME/.zshrc" "$HOME/.profile"; do
      if [ -f "$rc" ] && ! grep -q "$BIN_DIR" "$rc" 2>/dev/null; then
        printf '\nexport PATH="%%s:$PATH"\n' "$BIN_DIR" >> "$rc"
      fi
    done
    export PATH="${BIN_DIR}:$PATH"
    ;;
esac

echo "[lyon] Installed to ${BIN_DIR}/lyon"
"${BIN_DIR}/lyon" doctor || true
echo ""
echo "Ready! Run: lyon"
`, origin, apiKey)

	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func (s *PublicServer) handleInstallPS1(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	apiKey := strings.TrimSpace(os.Getenv("LYON_INSTALL_API_KEY"))
	if apiKey == "" {
		apiKey = "lyon_user_dev_key"
	}
	script := fmt.Sprintf(`$ErrorActionPreference = "Stop"
$RuntimeUrl = if ($env:LYON_RUNTIME_URL) { $env:LYON_RUNTIME_URL } else { "%s" }
$ApiKey = if ($env:LYON_API_KEY) { $env:LYON_API_KEY } else { "%s" }
$BinDir = Join-Path $env:USERPROFILE ".local\bin"
$CfgDir = Join-Path $env:USERPROFILE ".config\lyonex"

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
New-Item -ItemType Directory -Force -Path $CfgDir | Out-Null

$LyonPath = Join-Path $BinDir "lyon.exe"
$DaemonPath = Join-Path $BinDir "ws-daemon.exe"

Write-Host "[lyon] Downloading lyon.exe & ws-daemon.exe from $RuntimeUrl..."
Invoke-WebRequest -UseBasicParsing -Uri "$RuntimeUrl/downloads/windows-amd64/lyon.exe" -OutFile $LyonPath
Invoke-WebRequest -UseBasicParsing -Uri "$RuntimeUrl/downloads/windows-amd64/ws-daemon.exe" -OutFile $DaemonPath

$cfg = @{
  runtime_url   = $RuntimeUrl
  user_api_key  = $ApiKey
  ws_daemon_bin = $DaemonPath
} | ConvertTo-Json -Depth 3
Set-Content -Path (Join-Path $CfgDir "config.json") -Value $cfg -Encoding UTF8

$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*$BinDir*") {
  [Environment]::SetEnvironmentVariable("Path", "$BinDir;$userPath", "User")
  $env:Path = "$BinDir;$env:Path"
}

Write-Host "[lyon] Installed to $LyonPath"
& $LyonPath doctor
Write-Host ""
Write-Host "Ready! Run: lyon"
`, origin, apiKey)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func (s *PublicServer) handleDownloadBinary(w http.ResponseWriter, r *http.Request) {
	platform := strings.TrimSpace(r.PathValue("platform"))
	file := strings.TrimSpace(r.PathValue("file"))
	switch platform {
	case "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64":
	default:
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "unsupported platform")
		return
	}
	switch file {
	case "lyon", "lyon.exe", "ws-daemon", "ws-daemon.exe":
	default:
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "unsupported binary")
		return
	}
	fullPath := filepath.Join(s.downloadsDir(), platform, file)
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "binary not available on this server")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", file))
	http.ServeFile(w, r, fullPath)
}
