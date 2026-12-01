package theme

import "charm.land/lipgloss/v2"

// Styles never set a base background, so terminal transparency survives.
type Styles struct {
	P                      Palette
	Border, BorderFocused  lipgloss.Style
	Title, TitleFocused    lipgloss.Style
	Footer, FooterKey      lipgloss.Style
	Cursor, CursorRow      lipgloss.Style
	Muted, Null, Error, Ok lipgloss.Style
	Header, HeaderPK       lipgloss.Style
	Text                   lipgloss.Style
	Modal                  lipgloss.Style
}

func NewStyles(p Palette) Styles {
	s := lipgloss.NewStyle()
	return Styles{
		P:             p,
		Border:        s.Foreground(p.Muted),
		BorderFocused: s.Foreground(p.Accent),
		Title:         s.Foreground(p.Foreground),
		TitleFocused:  s.Foreground(p.Accent).Bold(true),
		Footer:        s.Foreground(p.DarkForeground),
		FooterKey:     s.Foreground(p.Accent),
		Cursor:        s.Background(p.Accent).Foreground(p.DarkBackground).Bold(true),
		CursorRow:     s.Background(p.Selection),
		Muted:         s.Foreground(p.Muted),
		Null:          s.Foreground(p.Muted).Italic(true),
		Error:         s.Foreground(p.Red),
		Ok:            s.Foreground(p.Green),
		Header:        s.Foreground(p.Foreground).Bold(true),
		HeaderPK:      s.Foreground(p.Yellow).Bold(true),
		Text:          s.Foreground(p.Foreground),
		Modal:         s.Border(lipgloss.RoundedBorder()).BorderForeground(p.Accent).Padding(0, 1),
	}
}

// Badge renders text in a connection colour.
func (s Styles) Badge(colorName, text string) string {
	return lipgloss.NewStyle().Foreground(s.P.Named(colorName)).Bold(true).Render(text)
}
