package hands

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

var snapshotExcludedDirs = map[string]struct{}{
	"node_modules":    {},
	".venv":           {},
	"target":          {},
	"__pycache__":     {},
	".worktrees":      {},
	".lyon-worktrees": {},
	".lyon-trash":     {},
	"tmp":             {},
}

type snapshotManifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}

type snapshotManifest struct {
	SnapshotID       string                 `json:"snapshot_id"`
	ParentSnapshotID string                 `json:"parent_snapshot_id,omitempty"`
	CreatedAt        time.Time              `json:"created_at"`
	FileCount        int                    `json:"file_count"`
	TotalBytes       int64                  `json:"total_bytes"`
	Files            []snapshotManifestFile `json:"files"`
}

func (d *Daemon) handleSnapshot(ctx context.Context, frame *handsv1.HostFrame) (*handsv1.ResultFrame, error) {
	req := frame.Snapshot
	if req == nil {
		return nil, newHandsError(CodeInvalidArg, "missing snapshot request", nil)
	}
	if d.mode == ModeLocal {
		return nil, newHandsError(CodeLocalUnsupported, "snapshot backup/restore is unsupported in LOCAL mode", nil)
	}

	switch req.Op {
	case handsv1.SnapshotOpBackup:
		return d.snapshotBackup(ctx, req)
	case handsv1.SnapshotOpRestore:
		return d.snapshotRestore(ctx, req)
	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported snapshot op: %q", req.Op), nil)
	}
}

func (d *Daemon) snapshotBackup(ctx context.Context, req *handsv1.SnapshotReq) (*handsv1.ResultFrame, error) {
	if req.ArchiveTransferURL == "" {
		return nil, newHandsError(CodeInvalidArg, "archive_transfer_url is required for BACKUP", nil)
	}

	root, _, err := openScope(d.rootDir, d.mode, "")
	if err != nil {
		return nil, err
	}
	defer root.Close()

	manifest := snapshotManifest{
		SnapshotID:       req.SnapshotID,
		ParentSnapshotID: req.ParentSnapshotID,
		CreatedAt:        time.Now().UTC(),
		Files:            make([]snapshotManifestFile, 0, 64),
	}

	pr, pw := io.Pipe()
	streamErrCh := make(chan error, 1)

	go func() {
		gzw := gzip.NewWriter(pw)
		tw := tar.NewWriter(gzw)

		werr := fs.WalkDir(root.FS(), ".", func(p string, de fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return err
			}
			if p == "." {
				return nil
			}
			if strings.HasPrefix(p, "/tmp") || p == "/tmp" {
				if de.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if de.IsDir() {
				if _, skip := snapshotExcludedDirs[de.Name()]; skip {
					return fs.SkipDir
				}
				return nil
			}
			// Skip symlinks and non-regular files to stay strictly inside os.Root.
			info, ierr := root.Lstat(p)
			if ierr != nil || !info.Mode().IsRegular() {
				return nil
			}

			data, mode, rerr := rootReadFile(root, p)
			if rerr != nil {
				return rerr
			}

			hdr := &tar.Header{
				Name:    p,
				Size:    int64(len(data)),
				Mode:    int64(mode),
				ModTime: info.ModTime(),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if _, err := tw.Write(data); err != nil {
				return err
			}

			manifest.Files = append(manifest.Files, snapshotManifestFile{
				Path:   p,
				Size:   int64(len(data)),
				SHA256: ComputeETag(data),
				Mode:   uint32(mode),
			})
			manifest.FileCount++
			manifest.TotalBytes += int64(len(data))
			return nil
		})

		closeTarErr := tw.Close()
		closeGzErr := gzw.Close()
		finalErr := werr
		if finalErr == nil {
			finalErr = closeTarErr
		}
		if finalErr == nil {
			finalErr = closeGzErr
		}
		if finalErr != nil {
			_ = pw.CloseWithError(finalErr)
		} else {
			_ = pw.Close()
		}
		streamErrCh <- finalErr
	}()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, req.ArchiveTransferURL, pr)
	if err != nil {
		_ = pr.Close()
		<-streamErrCh
		return nil, newHandsError(CodeInvalidArg, "invalid archive_transfer_url", err)
	}
	httpReq.Header.Set("Content-Type", "application/gzip")

	resp, doErr := http.DefaultClient.Do(httpReq)
	streamErr := <-streamErrCh
	if resp != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if streamErr != nil {
		return nil, newHandsError(CodeInternal, "snapshot archive stream failed", streamErr)
	}
	if doErr != nil {
		return nil, newHandsError(CodeInternal, "upload snapshot archive failed", doErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("archive upload returned HTTP %d", resp.StatusCode), nil)
	}

	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, newHandsError(CodeInternal, "marshal snapshot manifest", err)
	}

	if req.ManifestUploadURL != "" {
		mReq, err := http.NewRequestWithContext(ctx, http.MethodPut, req.ManifestUploadURL, bytes.NewReader(manifestJSON))
		if err != nil {
			return nil, newHandsError(CodeInvalidArg, "invalid manifest_upload_url", err)
		}
		mReq.Header.Set("Content-Type", "application/json")
		mResp, merr := http.DefaultClient.Do(mReq)
		if merr != nil {
			return nil, newHandsError(CodeInternal, "upload snapshot manifest failed", merr)
		}
		_, _ = io.Copy(io.Discard, mResp.Body)
		_ = mResp.Body.Close()
		if mResp.StatusCode < 200 || mResp.StatusCode >= 300 {
			return nil, newHandsError(CodeInternal, fmt.Sprintf("manifest upload returned HTTP %d", mResp.StatusCode), nil)
		}
	}

	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: manifestJSON,
	}, nil
}

func (d *Daemon) snapshotRestore(ctx context.Context, req *handsv1.SnapshotReq) (*handsv1.ResultFrame, error) {
	if req.ArchiveTransferURL == "" {
		return nil, newHandsError(CodeInvalidArg, "archive_transfer_url is required for RESTORE", nil)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.ArchiveTransferURL, nil)
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "invalid archive_transfer_url", err)
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return nil, newHandsError(CodeInternal, "download snapshot archive failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("archive download returned HTTP %d", resp.StatusCode), nil)
	}

	gzr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "invalid gzip snapshot archive", err)
	}
	defer gzr.Close()

	root, _, err := openScope(d.rootDir, d.mode, "")
	if err != nil {
		return nil, err
	}
	defer root.Close()

	tr := tar.NewReader(gzr)
	restoredFiles := 0
	var restoredBytes int64

	for {
		hdr, terr := tr.Next()
		if errors.Is(terr, io.EOF) {
			break
		}
		if terr != nil {
			return nil, newHandsError(CodeInvalidArg, "corrupt tar archive", terr)
		}

		rel, cerr := CleanRelPath(strings.TrimPrefix(hdr.Name, "./"), true)
		if cerr != nil {
			return nil, cerr
		}
		if rel == "." {
			continue
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := rootMkdirAll(root, rel, 0o755); err != nil {
				return nil, err
			}
		case tar.TypeReg:
			data, rerr := io.ReadAll(tr)
			if rerr != nil {
				return nil, newHandsError(CodeInternal, fmt.Sprintf("read tar entry %q", rel), rerr)
			}
			perm := os.FileMode(hdr.Mode) & 0o777
			if perm == 0 {
				perm = 0o644
			}
			if err := rootAtomicWrite(root, rel, data, perm); err != nil {
				return nil, err
			}
			restoredFiles++
			restoredBytes += int64(len(data))
		default:
			// Refuse symlinks/hardlinks/device entries inside snapshot archives.
			return nil, newHandsError(CodeEACCES, fmt.Sprintf("disallowed tar entry type %d for %q", hdr.Typeflag, rel), nil)
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"snapshot_id":    req.SnapshotID,
		"restored_files": restoredFiles,
		"restored_bytes": restoredBytes,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}
