package gateway

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

func sanitizeReply(reply *seams.ReplyTo) bool {
	reply.MessageID = strings.TrimSpace(reply.MessageID)
	reply.Excerpt = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, reply.Excerpt)
	reply.Excerpt = redact.Text(strings.Join(strings.Fields(reply.Excerpt), " "))
	return reply.Excerpt != "" && !strings.ContainsRune(reply.Excerpt, utf8.RuneError) && utf8.RuneCountInString(reply.Excerpt) <= 500
}

// A message ID is the canonical decimal sequence of a committed public message.
func (s *PublicServer) publicMessage(ctx context.Context, th *seams.Thread, id string) error {
	seq, err := strconv.ParseInt(id, 10, 64)
	if err != nil || seq < 1 || strconv.FormatInt(seq, 10) != id || seq > th.LastEventSeq {
		return seams.ErrNotFound
	}
	events, err := s.repo.ListThreadEvents(ctx, th.ThreadID, seq-1, true, 1)
	if err != nil {
		return err
	}
	if len(events) == 0 || events[0].Seq != seq {
		return seams.ErrNotFound
	}
	m, ok := s.transcriptMessage(ctx, th.UserID, events[0])
	if !ok || m.MessageID != id {
		return seams.ErrNotFound
	}
	return nil
}

// Unicode 17 Emoji bases, excluding keycaps, regional indicators and modifiers
// (handled separately). Accept one sequence, including skin tones and ZWJ joins.
const emojiBase = `[©®‼⁉™ℹ↔-↙↩-↪⌚-⌛⌨⏏⏩-⏳⏸-⏺Ⓜ▪-▫▶◀◻-◾☀-☄☎☑☔-☕☘☝` +
	`☠☢-☣☦☪☮-☯☸-☺♀♂♈-♓♟-♠♣♥-♦♨♻♾-♿⚒-⚗⚙⚛-⚜⚠-⚡⚧⚪-⚫⚰-⚱⚽-⚾⛄-⛅` +
	`⛈⛎-⛏⛑⛓-⛔⛩-⛪⛰-⛵⛷-⛺⛽✂✅✈-✍✏✒✔✖✝✡✨✳-✴❄❇❌❎❓-❕` +
	`❗❣-❤➕-➗➡➰➿⤴-⤵⬅-⬇⬛-⬜⭐⭕〰〽㊗㊙🀄🃏🅰-🅱🅾-🅿🆎🆑-🆚🈁-🈂🈚🈯` +
	`🈲-🈺🉐-🉑🌀-🌡🌤-🎓🎖-🎗🎙-🎛🎞-🏰🏳-🏵🏷-🏺🐀-📽📿-🔽🕉-🕎🕐-🕧🕯-🕰🕳-🕺🖇🖊-🖍🖐🖕-🖖🖤-🖥🖨🖱-🖲🖼🗂-🗄` +
	`🗑-🗓🗜-🗞🗡🗣🗨🗯🗳🗺-🙏🚀-🛅🛋-🛒🛕-🛘🛜-🛥🛩🛫-🛬🛰🛳-🛼🟠-🟫🟰🤌-🤺🤼-🥅🥇-🧿🩰-🩼🪀-🪊🪎-🫆` +
	`🫈🫍-🫜🫟-🫪🫯-🫸]\x{FE0F}?[🏻-🏿]?`

var emojiSequence = regexp.MustCompile(`^(?:[#*0-9]\x{FE0F}?\x{20E3}|[🇦-🇿]{2}|` + emojiBase + `(?:\x{200D}` + emojiBase + `)*)$`)

func validEmoji(s string) bool {
	return len(s) <= 32 && utf8.ValidString(s) && emojiSequence.MatchString(s)
}

func (s *PublicServer) handleToggleReaction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	if err := s.requireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	th, err := s.getAuthorizedThread(ctx, p, r.PathValue("tid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	if th.UserID != p.UserID {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	var req struct {
		Emoji     string `json:"emoji"`
		RequestID string `json:"request_id"`
	}
	if decodeStrictJSON(r, &req, false) != nil || !validEmoji(req.Emoji) || req.RequestID != "" && uuid.Validate(req.RequestID) != nil {
		writeError(w, r, 400, "INVALID", "invalid emoji or request_id")
		return
	}
	id := r.PathValue("message_id")
	if err := s.publicMessage(ctx, th, id); err != nil {
		mapError(w, r, err)
		return
	}
	reaction, err := s.repo.ToggleReaction(ctx, th.ThreadID, req.RequestID, seams.Reaction{UserID: p.UserID, MessageID: id, Emoji: req.Emoji})
	if err != nil {
		mapError(w, r, err)
		return
	}
	s.publishWake(ctx, seams.WakeThreadChannel(th.ThreadID))
	writeJSON(w, 200, reaction)
}
