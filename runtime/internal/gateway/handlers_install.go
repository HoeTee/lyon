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
	apiKey := strings.TrimSpace(os.Getenv("LYONBRUV_INSTALL_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("LYON_INSTALL_API_KEY"))
	}
	script := fmt.Sprintf(`#!/usr/bin/env sh
set -eu

RUNTIME_URL="${LYONBRUV_RUNTIME_URL:-${LYON_RUNTIME_URL:-%s}}"
API_KEY="${LYONBRUV_API_KEY:-${LYON_API_KEY:-%s}}"
BIN_DIR="${LYONBRUV_BIN_DIR:-${LYON_BIN_DIR:-$HOME/.local/bin}}"
CFG_BASE="${XDG_CONFIG_HOME:-$HOME/.config}"
CFG_DIR="${CFG_BASE}/lyonbruv"
CFG_FILE="${CFG_DIR}/config.json"
LEGACY_LYSEN_CFG="${CFG_BASE}/lysen/config.json"
LEGACY_LYONEX_CFG="${CFG_BASE}/lyonex/config.json"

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

echo "[lyonbruv] Downloading lyonbruv & ws-daemon (${PLATFORM}) from ${RUNTIME_URL}..."
curl -fsSL "${RUNTIME_URL}/downloads/${PLATFORM}/lyonbruv" -o "${BIN_DIR}/lyonbruv.tmp"
chmod +x "${BIN_DIR}/lyonbruv.tmp"
mv -f "${BIN_DIR}/lyonbruv.tmp" "${BIN_DIR}/lyonbruv"

if curl -fsSL "${RUNTIME_URL}/downloads/${PLATFORM}/ws-daemon" -o "${BIN_DIR}/ws-daemon.tmp" 2>/dev/null; then
  chmod +x "${BIN_DIR}/ws-daemon.tmp"
  mv -f "${BIN_DIR}/ws-daemon.tmp" "${BIN_DIR}/ws-daemon"
fi

# Locate existing config to preserve fields (lyonbruv -> lysen -> lyonex; never touch ~/.config/lyon).
SRC_CFG=""
for src in "$CFG_FILE" "$LEGACY_LYSEN_CFG" "$LEGACY_LYONEX_CFG"; do
  if [ -f "$src" ]; then
    SRC_CFG="$src"
    break
  fi
done

json_escape() {
  printf '%%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

WS_BIN="${BIN_DIR}/ws-daemon"
TMP_CFG="${CFG_FILE}.tmp.$$"

if command -v python3 >/dev/null 2>&1; then
  SRC_CFG="$SRC_CFG" RUNTIME_URL="$RUNTIME_URL" API_KEY="$API_KEY" WS_BIN="$WS_BIN" TMP_CFG="$TMP_CFG" python3 - <<'PYEOF'
import json, os
cfg = {}
src = os.environ.get("SRC_CFG", "")
if src and os.path.isfile(src):
    try:
        with open(src, "r", encoding="utf-8") as f:
            loaded = json.load(f)
            if isinstance(loaded, dict):
                cfg = loaded
    except Exception:
        cfg = {}
cfg["runtime_url"] = os.environ["RUNTIME_URL"]
cfg["ws_daemon_bin"] = os.environ["WS_BIN"]
api_key = os.environ.get("API_KEY", "")
if api_key:
    cfg["user_api_key"] = api_key
with open(os.environ["TMP_CFG"], "w", encoding="utf-8") as f:
    json.dump(cfg, f, indent=2, ensure_ascii=False)
    f.write("\n")
PYEOF
elif command -v jq >/dev/null 2>&1; then
  BASE_JSON="{}"
  if [ -n "$SRC_CFG" ] && jq empty "$SRC_CFG" >/dev/null 2>&1; then
    BASE_JSON="$(cat "$SRC_CFG")"
  fi
  if [ -n "$API_KEY" ]; then
    printf '%%s' "$BASE_JSON" | jq --arg u "$RUNTIME_URL" --arg b "$WS_BIN" --arg k "$API_KEY" \
      '. + {runtime_url: $u, ws_daemon_bin: $b, user_api_key: $k}' > "$TMP_CFG"
  else
    printf '%%s' "$BASE_JSON" | jq --arg u "$RUNTIME_URL" --arg b "$WS_BIN" \
      '. + {runtime_url: $u, ws_daemon_bin: $b}' > "$TMP_CFG"
  fi
else
  if [ -z "$API_KEY" ] && [ -n "$SRC_CFG" ]; then
    API_KEY="$(sed -n 's/.*"user_api_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$SRC_CFG" | head -n 1 || true)"
  fi
  ADMIN_KEY=""
  LANG_VAL=""
  if [ -n "$SRC_CFG" ]; then
    ADMIN_KEY="$(sed -n 's/.*"admin_api_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$SRC_CFG" | head -n 1 || true)"
    LANG_VAL="$(sed -n 's/.*"lang"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$SRC_CFG" | head -n 1 || true)"
  fi
  {
    printf '{\n'
    printf '  "runtime_url": "%%s"' "$(json_escape "$RUNTIME_URL")"
    if [ -n "$API_KEY" ]; then
      printf ',\n  "user_api_key": "%%s"' "$(json_escape "$API_KEY")"
    fi
    if [ -n "$ADMIN_KEY" ]; then
      printf ',\n  "admin_api_key": "%%s"' "$(json_escape "$ADMIN_KEY")"
    fi
    if [ -n "$LANG_VAL" ]; then
      printf ',\n  "lang": "%%s"' "$(json_escape "$LANG_VAL")"
    fi
    printf ',\n  "ws_daemon_bin": "%%s"\n' "$(json_escape "$WS_BIN")"
    printf '}\n'
  } > "$TMP_CFG"
fi

chmod 600 "$TMP_CFG"
mv -f "$TMP_CFG" "$CFG_FILE"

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

echo "[lyonbruv] Installed to ${BIN_DIR}/lyonbruv"
if [ -n "$API_KEY" ] || grep -q '"user_api_key"' "$CFG_FILE" 2>/dev/null; then
  "${BIN_DIR}/lyonbruv" doctor || true
  echo ""
  echo "Ready! Run: lyonbruv"
else
  echo ""
  echo "Installed! Run 'lyonbruv' to sign in (or register an account) and start."
fi
`, origin, apiKey)

	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func (s *PublicServer) handleInstallPS1(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	apiKey := strings.TrimSpace(os.Getenv("LYONBRUV_INSTALL_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("LYON_INSTALL_API_KEY"))
	}
	script := fmt.Sprintf(`$ErrorActionPreference = "Stop"
$RuntimeUrl = if ($env:LYONBRUV_RUNTIME_URL) { $env:LYONBRUV_RUNTIME_URL } elseif ($env:LYON_RUNTIME_URL) { $env:LYON_RUNTIME_URL } else { "%s" }
$ApiKey = if ($env:LYONBRUV_API_KEY) { $env:LYONBRUV_API_KEY } elseif ($env:LYON_API_KEY) { $env:LYON_API_KEY } else { "%s" }
$BinDir = if ($env:LYONBRUV_BIN_DIR) { $env:LYONBRUV_BIN_DIR } elseif ($env:LYON_BIN_DIR) { $env:LYON_BIN_DIR } else { Join-Path $env:USERPROFILE ".local\bin" }
$CfgDir = Join-Path $env:USERPROFILE ".config\lyonbruv"
$CfgFile = Join-Path $CfgDir "config.json"
$LegacyLysenCfg = Join-Path $env:USERPROFILE ".config\lysen\config.json"
$LegacyLyonexCfg = Join-Path $env:USERPROFILE ".config\lyonex\config.json"

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
New-Item -ItemType Directory -Force -Path $CfgDir | Out-Null

$CliPath = Join-Path $BinDir "lyonbruv.exe"
$DaemonPath = Join-Path $BinDir "ws-daemon.exe"

Write-Host "[lyonbruv] Downloading lyonbruv.exe & ws-daemon.exe from $RuntimeUrl..."
Invoke-WebRequest -UseBasicParsing -Uri "$RuntimeUrl/downloads/windows-amd64/lyonbruv.exe" -OutFile $CliPath
Invoke-WebRequest -UseBasicParsing -Uri "$RuntimeUrl/downloads/windows-amd64/ws-daemon.exe" -OutFile $DaemonPath

$cfg = @{}
foreach ($src in @($CfgFile, $LegacyLysenCfg, $LegacyLyonexCfg)) {
  if (Test-Path $src) {
    try {
      $prev = Get-Content $src -Raw | ConvertFrom-Json
      if ($prev) {
        foreach ($p in $prev.PSObject.Properties) {
          $cfg[$p.Name] = $p.Value
        }
        break
      }
    } catch {}
  }
}

$cfg["runtime_url"] = $RuntimeUrl
$cfg["ws_daemon_bin"] = $DaemonPath
if ($ApiKey) { $cfg["user_api_key"] = $ApiKey }
$cfg | ConvertTo-Json -Depth 5 | Set-Content -Path $CfgFile -Encoding UTF8

$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if ($userPath -notlike "*$BinDir*") {
  [Environment]::SetEnvironmentVariable("Path", "$BinDir;$userPath", "User")
  $env:Path = "$BinDir;$env:Path"
}

Write-Host "[lyonbruv] Installed to $CliPath"
if ($cfg["user_api_key"]) {
  & $CliPath doctor
  Write-Host ""
  Write-Host "Ready! Run: lyonbruv"
} else {
  Write-Host ""
  Write-Host "Installed! Run 'lyonbruv' to sign in (or register an account) and start."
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
	case "lyonbruv", "lyonbruv.exe", "lyonbruv-skydive", "lyonbruv-skydive.exe",
		"ws-daemon", "ws-daemon.exe":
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
