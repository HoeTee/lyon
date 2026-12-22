package bootstrap

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
)

const (
	devJWTSecret        = "lyon-dev-jwt-secret"
	devCredentialKey    = "lyon-dev-credential-master-key"
	devUserAPIKey       = "lyon_user_dev_key"
	devAdminAPIKey      = "lyon_admin_dev_key"
	devMinIOAccessKey   = "lyonminio"
	devMinIOSecretKey   = "lyonminiosecret123"
)

// IsDevMode returns true ONLY when LYON_DEV_MODE is explicitly set to "true" (case-insensitive).
// Production deployments leave LYON_DEV_MODE unset or false and fail closed on missing secrets.
func IsDevMode() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("LYON_DEV_MODE")), "true")
}

// ValidateSecrets checks required secrets for the given lyon-core role before starting listeners.
// Outside LYON_DEV_MODE=true, missing production secrets fail closed with an actionable error.
func ValidateSecrets(role string) error {
	if IsDevMode() {
		return nil
	}
	var missing []string
	if role == "control" || role == "all" {
		if strings.TrimSpace(os.Getenv("JWT_SECRET")) == "" {
			missing = append(missing, "JWT_SECRET")
		}
		if strings.TrimSpace(os.Getenv("LYON_CREDENTIAL_KEY")) == "" {
			missing = append(missing, "LYON_CREDENTIAL_KEY")
		}
	}
	if role == "control" || role == "brain" {
		if strings.TrimSpace(os.Getenv("INTERNAL_AI_TOKEN")) == "" {
			missing = append(missing, "INTERNAL_AI_TOKEN")
		}
	}
	if ep := strings.TrimSpace(envOr("MINIO_ENDPOINT", os.Getenv("OSS_ENDPOINT"))); ep != "" {
		access := strings.TrimSpace(envOr("MINIO_ROOT_USER", os.Getenv("OSS_ACCESS_KEY_ID")))
		secret := strings.TrimSpace(envOr("MINIO_ROOT_PASSWORD", os.Getenv("OSS_ACCESS_KEY_SECRET")))
		if access == "" {
			missing = append(missing, "MINIO_ROOT_USER")
		}
		if secret == "" {
			missing = append(missing, "MINIO_ROOT_PASSWORD")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required production secrets for role %q: %s (set them explicitly or opt in to local dev defaults with LYON_DEV_MODE=true)", role, strings.Join(missing, ", "))
	}
	return nil
}

// ResolveJWTSecret returns JWT_SECRET, or the local dev fallback with a WARN log when LYON_DEV_MODE=true.
func ResolveJWTSecret(logger *slog.Logger) (string, error) {
	if v := strings.TrimSpace(os.Getenv("JWT_SECRET")); v != "" {
		return v, nil
	}
	if IsDevMode() {
		if logger != nil {
			logger.Warn("LYON_DEV_MODE=true: using insecure development JWT_SECRET fallback; never use in production")
		}
		return devJWTSecret, nil
	}
	return "", errors.New("JWT_SECRET is required (or set LYON_DEV_MODE=true for local development)")
}

// ResolveCredentialKey returns LYON_CREDENTIAL_KEY, or the local dev fallback with a WARN log when LYON_DEV_MODE=true.
func ResolveCredentialKey(logger *slog.Logger) (string, error) {
	if v := strings.TrimSpace(os.Getenv("LYON_CREDENTIAL_KEY")); v != "" {
		return v, nil
	}
	if IsDevMode() {
		if logger != nil {
			logger.Warn("LYON_DEV_MODE=true: using insecure development LYON_CREDENTIAL_KEY fallback; never use in production")
		}
		return devCredentialKey, nil
	}
	return "", errors.New("LYON_CREDENTIAL_KEY is required (or set LYON_DEV_MODE=true for local development)")
}

// ResolveInternalToken validates or generates INTERNAL_AI_TOKEN for the given role.
// Split roles ("control", "brain") require an explicit INTERNAL_AI_TOKEN outside LYON_DEV_MODE=true.
func ResolveInternalToken(role string, logger *slog.Logger) (string, error) {
	if tok := strings.TrimSpace(os.Getenv("INTERNAL_AI_TOKEN")); tok != "" {
		return tok, nil
	}
	if role == "all" {
		gen, err := secretbox.GenerateToken("int_")
		if err != nil {
			return "", fmt.Errorf("generate internal token: %w", err)
		}
		return gen, nil
	}
	if IsDevMode() {
		if logger != nil {
			logger.Warn("LYON_DEV_MODE=true: INTERNAL_AI_TOKEN is empty in split-role mode; internal endpoints will reject requests until configured", "role", role)
		}
		return "", nil
	}
	return "", fmt.Errorf("INTERNAL_AI_TOKEN is required for split role %q (or set LYON_DEV_MODE=true for local development)", role)
}

// ResolveMinIOCredentials returns explicit MinIO/OSS credentials, failing closed outside LYON_DEV_MODE=true.
func ResolveMinIOCredentials(logger *slog.Logger) (accessKey, secretKey string, err error) {
	accessKey = strings.TrimSpace(envOr("MINIO_ROOT_USER", os.Getenv("OSS_ACCESS_KEY_ID")))
	secretKey = strings.TrimSpace(envOr("MINIO_ROOT_PASSWORD", os.Getenv("OSS_ACCESS_KEY_SECRET")))
	if accessKey != "" && secretKey != "" {
		return accessKey, secretKey, nil
	}
	if IsDevMode() {
		if accessKey == "" {
			accessKey = devMinIOAccessKey
		}
		if secretKey == "" {
			secretKey = devMinIOSecretKey
		}
		if logger != nil {
			logger.Warn("LYON_DEV_MODE=true: using insecure development MinIO credentials fallback; never use in production")
		}
		return accessKey, secretKey, nil
	}
	return "", "", errors.New("MINIO_ROOT_USER and MINIO_ROOT_PASSWORD (or OSS_ACCESS_KEY_ID/OSS_ACCESS_KEY_SECRET) are required when MINIO_ENDPOINT is configured (or set LYON_DEV_MODE=true for local development)")
}

// ResolveStaticAPIKeys returns configured static API keys. Hardcoded dev keys are ONLY registered
// when LYON_DEV_MODE=true (with a visible WARN log).
func ResolveStaticAPIKeys(logger *slog.Logger) map[string]authdefault.StaticKey {
	staticKeys := map[string]authdefault.StaticKey{}
	dev := IsDevMode()
	if uk := strings.TrimSpace(os.Getenv("USER_API_KEY")); uk != "" {
		staticKeys[uk] = authdefault.StaticKey{UserID: envOr("DEFAULT_USER_ID", "user-1"), Role: "user"}
	} else if dev {
		staticKeys[devUserAPIKey] = authdefault.StaticKey{UserID: "user-1", Role: "user"}
		if logger != nil {
			logger.Warn("LYON_DEV_MODE=true: registering insecure development static USER_API_KEY fallback; never use in production")
		}
	}
	if ak := strings.TrimSpace(os.Getenv("ADMIN_API_KEY")); ak != "" {
		staticKeys[ak] = authdefault.StaticKey{UserID: envOr("DEFAULT_ADMIN_ID", "admin-1"), Role: "admin"}
	} else if dev {
		staticKeys[devAdminAPIKey] = authdefault.StaticKey{UserID: "admin-1", Role: "admin"}
		if logger != nil {
			logger.Warn("LYON_DEV_MODE=true: registering insecure development static ADMIN_API_KEY fallback; never use in production")
		}
	}
	return staticKeys
}
