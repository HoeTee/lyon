package core

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/king-ly01/lyon-core/internal/seams"
)

const maxImageBytes = 4 << 20

// Only hydrate the retained tail. Checkpoints and summaries never carry image bytes.
func (b *Brain) hydrateAttachments(ctx context.Context, thread *seams.Thread, history []indexedMessage, msgs []seams.ChatMessage) {
	remaining, bytesLeft := 6, 12<<20
	// The run loop appends its transient desktop capture after context assembly.
	if tc := getToolExecCtx(ctx); tc != nil && tc.activeRun != nil {
		if shot := tc.activeRun.screenshot.Load(); shot != nil {
			_, encoded, _ := strings.Cut(*shot, ",")
			bytesLeft -= base64.RawStdEncoding.DecodedLen(len(strings.TrimRight(encoded, "=")))
			remaining--
		}
	}
	for i := len(history) - 1; i >= 0; i-- {
		msg := &msgs[i]
		if len(history[i].attachmentIDs) == 0 || msg.Role != "user" {
			continue
		}
		var notes strings.Builder
		for _, id := range history[i].attachmentIDs {
			art, err := b.Repo.GetArtifact(ctx, thread.UserID, id)
			if err != nil || art == nil || art.UserID != thread.UserID || art.ArtifactID != id || (art.SessionID != "" && art.SessionID != thread.SessionID) {
				fmt.Fprintf(&notes, "\n[Attachment unavailable: %.128q]", id)
				continue
			}
			if remaining > 0 && len(msg.ImageDataURLs) < 4 && bytesLeft > 0 {
				if data, mime := b.readPromptImage(ctx, thread.UserID, art, min(bytesLeft, maxImageBytes)); data != nil {
					msg.ImageDataURLs = append(msg.ImageDataURLs, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
					remaining--
					bytesLeft -= len(data)
					continue
				}
			}
			fmt.Fprintf(&notes, "\n[Attached file: %.96q (artifact_id=%.128q)]", art.Filename, id)
		}
		msg.Content += notes.String()
	}
}

func (b *Brain) readPromptImage(ctx context.Context, userID string, art *seams.Artifact, limit int) ([]byte, string) {
	if art.SizeBytes > int64(limit) || art.OSSKey == "" {
		return nil, ""
	}
	declared, _, _ := strings.Cut(art.MimeType, ";")
	mime := strings.ToLower(strings.TrimSpace(declared))
	if mime == "" || mime == "application/octet-stream" {
		switch ext := strings.ToLower(path.Ext(art.Filename)); ext {
		case ".jpg", ".jpeg":
			mime = "image/jpeg"
		case ".png", ".gif", ".webp":
			mime = "image/" + ext[1:]
		}
	}
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
	default:
		return nil, ""
	}
	data, err := getArtifactObject(ctx, b.Artifacts, userID, art.OSSKey)
	if err != nil || len(data) > limit || http.DetectContentType(data) != mime {
		return nil, ""
	}
	return data, mime
}
