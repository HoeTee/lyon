package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runDevS3Server provides a lightweight disk-backed S3-compatible server on :9000
// for offline / mirror-restricted k3d dev environments where pulling external minio images is blocked.
// Production deployments use real MinIO / AWS S3 / Aliyun OSS via values-prod.yaml.
func runDevS3Server(ctx context.Context, addr, dataDir string, logger *slog.Logger) int {
	if addr == "" {
		addr = ":9000"
	}
	if dataDir == "" {
		dataDir = "/data"
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		logger.Error("s3-dev mkdir failed", "dir", dataDir, "err", err)
		return 1
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/minio/health/ready" || r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		if trimmed == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		parts := strings.SplitN(trimmed, "/", 2)
		bucket := filepath.Clean(parts[0])
		if bucket == "." || bucket == ".." || strings.Contains(bucket, "/") {
			http.Error(w, "invalid bucket", http.StatusBadRequest)
			return
		}
		bucketDir := filepath.Join(dataDir, bucket)

		// Bucket-level operations
		if len(parts) == 1 || parts[1] == "" {
			switch r.Method {
			case http.MethodPut:
				if err := os.MkdirAll(bucketDir, 0o755); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusOK)
			case http.MethodGet:
				prefix := r.URL.Query().Get("prefix")
				type contentItem struct {
					Key string `xml:"Key"`
				}
				type listResp struct {
					XMLName     xml.Name      `xml:"ListBucketResult"`
					IsTruncated bool          `xml:"IsTruncated"`
					Contents    []contentItem `xml:"Contents"`
				}
				var out listResp
				_ = filepath.WalkDir(bucketDir, func(p string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return nil
					}
					rel, rerr := filepath.Rel(bucketDir, p)
					if rerr != nil {
						return nil
					}
					key := filepath.ToSlash(rel)
					if prefix == "" || strings.HasPrefix(key, prefix) {
						out.Contents = append(out.Contents, contentItem{Key: key})
					}
					return nil
				})
				w.Header().Set("Content-Type", "application/xml")
				_ = xml.NewEncoder(w).Encode(out)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
			return
		}

		// Object-level operations
		key := filepath.ToSlash(filepath.Clean("/" + parts[1]))
		key = strings.TrimPrefix(key, "/")
		if key == "" || strings.HasPrefix(key, "..") {
			http.Error(w, "invalid key", http.StatusBadRequest)
			return
		}
		objPath := filepath.Join(bucketDir, filepath.FromSlash(key))

		switch r.Method {
		case http.MethodPut:
			if err := os.MkdirAll(filepath.Dir(objPath), 0o755); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			tmp := objPath + ".tmp"
			f, err := os.Create(tmp)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if _, err := io.Copy(f, r.Body); err != nil {
				_ = f.Close()
				_ = os.Remove(tmp)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = f.Close()
			if err := os.Rename(tmp, objPath); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)

		case http.MethodGet, http.MethodHead:
			f, err := os.Open(objPath)
			if err != nil {
				if os.IsNotExist(err) {
					http.Error(w, "NoSuchKey", http.StatusNotFound)
					return
				}
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = io.Copy(w, f)
			}

		case http.MethodDelete:
			if err := os.Remove(objPath); err != nil && !os.IsNotExist(err) {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	srv := &http.Server{Addr: addr, Handler: mux}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	logger.Info("s3-dev server started", "addr", addr, "data_dir", dataDir)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("s3-dev server error", "err", err)
		return 1
	}
	return 0
}
