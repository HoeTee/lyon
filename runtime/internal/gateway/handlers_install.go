package gateway

import (
	"fmt"
	"net/http"
	"net/url"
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

const defaultSafeOrigin = "http://127.0.0.1:8080"

func isSafeOriginHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	// Reject any shell metacharacters, whitespace, quotes, or URL path/userinfo delimiters.
	if strings.ContainsAny(host, " \t\n\r'\"`$;|&\\<>()[]{}/?#@") {
		// Allow RFC 3986 IPv6 brackets ONLY when the entire host is a bracketed IPv6 literal with optional :port.
		if !strings.HasPrefix(host, "[") {
			return false
		}
		if strings.ContainsAny(host, " \t\n\r'\"`$;|&\\<>(){}/?#@") {
			return false
		}
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == ':' || c == '[' || c == ']'
		if !ok {
			return false
		}
	}
	return true
}

func sanitizeBaseOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if u.User != nil || !isSafeOriginHost(u.Host) {
		return "", false
	}
	return scheme + "://" + u.Host, true
}

func requestOrigin(r *http.Request) string {
	if explicit := strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")); explicit != "" {
		if safe, ok := sanitizeBaseOrigin(explicit); ok {
			return safe
		}
	}
	scheme := "http"
	if r != nil {
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			scheme = "https"
		}
		host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
		if idx := strings.IndexByte(host, ','); idx >= 0 {
			host = strings.TrimSpace(host[:idx])
		}
		if host == "" {
			host = strings.TrimSpace(r.Host)
		}
		if isSafeOriginHost(host) {
			return scheme + "://" + host
		}
	}
	return defaultSafeOrigin
}

func (s *PublicServer) handleInstallSh(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	apiKey := strings.TrimSpace(os.Getenv("LYSEN_INSTALL_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("LYON_INSTALL_API_KEY"))
	}
	script := fmt.Sprintf(`#!/usr/bin/env sh
set -eu

RUNTIME_URL="${LYSEN_RUNTIME_URL:-${LYON_RUNTIME_URL:-%s}}"
API_KEY="${LYSEN_API_KEY:-${LYON_API_KEY:-%s}}"
BIN_DIR="${LYSEN_BIN_DIR:-${LYON_BIN_DIR:-$HOME/.local/bin}}"
CFG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/lysen"
LEGACY_CFG_FILE="${XDG_CONFIG_HOME:-$HOME/.config}/lyonex/config.json"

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

echo "[lysen] Downloading lysen & ws-daemon (${PLATFORM}) from ${RUNTIME_URL}..."
curl -fsSL "${RUNTIME_URL}/downloads/${PLATFORM}/lysen" -o "${BIN_DIR}/lysen.tmp"
chmod +x "${BIN_DIR}/lysen.tmp"
mv -f "${BIN_DIR}/lysen.tmp" "${BIN_DIR}/lysen"

if curl -fsSL "${RUNTIME_URL}/downloads/${PLATFORM}/ws-daemon" -o "${BIN_DIR}/ws-daemon.tmp" 2>/dev/null; then
  chmod +x "${BIN_DIR}/ws-daemon.tmp"
  mv -f "${BIN_DIR}/ws-daemon.tmp" "${BIN_DIR}/ws-daemon"
fi

# Preserve or migrate existing user_api_key from lysen (or legacy lyonex) config unless explicitly provided.
if [ -z "$API_KEY" ]; then
  for src in "${CFG_DIR}/config.json" "$LEGACY_CFG_FILE"; do
    if [ -f "$src" ]; then
      API_KEY="$(sed -n 's/.*"user_api_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$src" | head -n 1 || true)"
      if [ -n "$API_KEY" ]; then
        break
      fi
    fi
  done
fi

if [ -n "$API_KEY" ]; then
cat > "${CFG_DIR}/config.json" <<EOF
{
  "runtime_url": "${RUNTIME_URL}",
  "user_api_key": "${API_KEY}",
  "ws_daemon_bin": "${BIN_DIR}/ws-daemon"
}
EOF
else
cat > "${CFG_DIR}/config.json" <<EOF
{
  "runtime_url": "${RUNTIME_URL}",
  "ws_daemon_bin": "${BIN_DIR}/ws-daemon"
}
EOF
fi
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

echo "[lysen] Installed to ${BIN_DIR}/lysen"
if [ -n "$API_KEY" ]; then
  "${BIN_DIR}/lysen" doctor || true
  echo ""
  echo "Ready! Run: lysen"
else
  echo ""
  echo "Installed! Run 'lysen' to sign in (or register an account) and start."
fi
`, origin, apiKey)

	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func (s *PublicServer) handleInstallPS1(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	apiKey := strings.TrimSpace(os.Getenv("LYSEN_INSTALL_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("LYON_INSTALL_API_KEY"))
	}
	script := fmt.Sprintf(`$ErrorActionPreference = "Stop"
$RuntimeUrl = if ($env:LYSEN_RUNTIME_URL) { $env:LYSEN_RUNTIME_URL } elseif ($env:LYON_RUNTIME_URL) { $env:LYON_RUNTIME_URL } else { "%s" }
$ApiKey = if ($env:LYSEN_API_KEY) { $env:LYSEN_API_KEY } elseif ($env:LYON_API_KEY) { $env:LYON_API_KEY } else { "%s" }
$BinDir = if ($env:LYSEN_BIN_DIR) { $env:LYSEN_BIN_DIR } elseif ($env:LYON_BIN_DIR) { $env:LYON_BIN_DIR } else { Join-Path $env:USERPROFILE ".local\bin" }
$CfgDir = Join-Path $env:USERPROFILE ".config\lysen"
$CfgFile = Join-Path $CfgDir "config.json"
$LegacyCfgFile = Join-Path $env:USERPROFILE ".config\lyonex\config.json"

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
New-Item -ItemType Directory -Force -Path $CfgDir | Out-Null

$LysenPath = Join-Path $BinDir "lysen.exe"
$DaemonPath = Join-Path $BinDir "ws-daemon.exe"

Write-Host "[lysen] Downloading lysen.exe & ws-daemon.exe from $RuntimeUrl..."
Invoke-WebRequest -UseBasicParsing -Uri "$RuntimeUrl/downloads/windows-amd64/lysen.exe" -OutFile $LysenPath
Invoke-WebRequest -UseBasicParsing -Uri "$RuntimeUrl/downloads/windows-amd64/ws-daemon.exe" -OutFile $DaemonPath

if (-not $ApiKey) {
  foreach ($src in @($CfgFile, $LegacyCfgFile)) {
    if (Test-Path $src) {
      try {
        $prev = Get-Content $src -Raw | ConvertFrom-Json
        if ($prev.user_api_key) { $ApiKey = $prev.user_api_key; break }
      } catch {}
    }
  }
}

$cfg = @{
  runtime_url   = $RuntimeUrl
  ws_daemon_bin = $DaemonPath
}
if ($ApiKey) { $cfg["user_api_key"] = $ApiKey }
$cfg | ConvertTo-Json -Depth 3 | Set-Content -Path $CfgFile -Encoding UTF8

$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*$BinDir*") {
  [Environment]::SetEnvironmentVariable("Path", "$BinDir;$userPath", "User")
  $env:Path = "$BinDir;$env:Path"
}

Write-Host "[lysen] Installed to $LysenPath"
if ($ApiKey) {
  & $LysenPath doctor
  Write-Host ""
  Write-Host "Ready! Run: lysen"
} else {
  Write-Host ""
  Write-Host "Installed! Run 'lysen' to sign in (or register an account) and start."
}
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
	case "lysen", "lysen.exe", "lysen-skydive", "lysen-skydive.exe",
		"ws-daemon", "ws-daemon.exe",
		"lyon", "lyon.exe", "lyon-skydive", "lyon-skydive.exe":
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
