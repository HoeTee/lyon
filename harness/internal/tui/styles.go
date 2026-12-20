package tui

import l "github.com/charmbracelet/lipgloss"

const (
	ThemeEdge  = "edge"
	ThemeSigil = "sigil"
)

type Styles struct{ Panel, Active, Heading, Muted, Good, Wait, Bad, Selected, Card, Status l.Style }

func NewStyles(theme string) Styles {
	fg := func(c string) l.Style { return l.NewStyle().Foreground(l.Color(c)) }
	border, accent := l.RoundedBorder(), "#22D3EE"
	if theme == ThemeSigil {
		border, accent = l.DoubleBorder(), "#C4B5FD"
	}
	box := l.NewStyle().Border(border).BorderForeground(l.Color("#334155"))
	active := box.BorderForeground(l.Color("#38BDF8"))
	return Styles{
		Panel:    box,
		Active:   active,
		Heading:  fg(accent).Bold(true),
		Muted:    fg("#94A3B8"),
		Good:     fg("#34D399"),
		Wait:     fg("#FBBF24"),
		Bad:      fg("#F87171"),
		Selected: fg("#38BDF8").Bold(true).Background(l.Color("#1E293B")),
		Card:     active.Padding(0, 1),
		Status:   fg("#94A3B8").Background(l.Color("#0F172A")),
	}
}
